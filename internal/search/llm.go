// Package search makes photos and videos findable by description. A vision
// model writes a caption and tags for each one, an embedding model turns
// that text into a vector, and a query is matched against both.
//
// The models are reached through an OpenAI-compatible HTTP API, so any
// local server works (LM Studio, Ollama, llama.cpp, vLLM).
package search

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Labels is what the vision model says about one image.
type Labels struct {
	Caption string   `json:"caption"`
	Tags    []string `json:"tags"`
	// Text is legible text in the image (signs, documents, screenshots).
	Text string `json:"text"`
	// Kind is "photo", "screenshot", "document", or "other".
	Kind string `json:"kind"`
}

// ErrUnavailable means the model server could not be reached or is failing;
// the request is worth repeating later. Other errors are about the input.
var ErrUnavailable = errors.New("model server unavailable")

// Client talks to an OpenAI-compatible model server.
type Client struct {
	// Endpoint is the base URL, with or without a trailing "/v1".
	Endpoint    string
	APIKey      string
	VisionModel string
	EmbedModel  string
	HTTP        *http.Client
	UsageIndex  *Index // optional persistent model call accounting

	// noEffort is set once the server rejects reasoning_effort.
	noEffort atomic.Bool
}

func (c *Client) url(p string) string {
	base := strings.TrimRight(c.Endpoint, "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + p
}

func (c *Client) post(ctx context.Context, p string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(p), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusNotFound {
		// 404 is a missing model or a wrong endpoint: a setup problem, not this input.
		return fmt.Errorf("%w: %s: %s", ErrUnavailable, resp.Status, snippet(rb))
	}
	if resp.StatusCode >= 400 {
		return &statusError{code: resp.StatusCode, body: snippet(rb)}
	}
	if err := json.Unmarshal(rb, out); err != nil {
		return fmt.Errorf("%w: unexpected reply: %s", ErrUnavailable, snippet(rb))
	}
	return nil
}

type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string { return fmt.Sprintf("model server said %d: %s", e.code, e.body) }

func snippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type chatReply struct {
	modelReplyMeta
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// chat sends one request. Reasoning is turned off because these are short
// factual tasks; servers that do not know the field get a second request
// without it.
func (c *Client) chat(ctx context.Context, operation string, msgs []chatMessage, maxTokens int, format any) (string, error) {
	body := map[string]any{
		"model": c.VisionModel, "messages": msgs, "temperature": 0.2, "max_tokens": maxTokens, "stream": false,
	}
	if format != nil {
		body["response_format"] = format
	}
	if !c.noEffort.Load() {
		body["reasoning_effort"] = "none"
		content, err := c.chatAttempt(ctx, operation, body)
		var se *statusError
		if !errors.As(err, &se) || se.code != http.StatusBadRequest || !strings.Contains(se.body, "reasoning") {
			return content, err
		}
		c.noEffort.Store(true)
		delete(body, "reasoning_effort")
	}
	return c.chatAttempt(ctx, operation, body)
}

func (c *Client) chatAttempt(ctx context.Context, operation string, body map[string]any) (content string, err error) {
	call := ModelCall{At: time.Now().UTC(), Operation: operation, Model: c.VisionModel}
	var out chatReply
	defer func() {
		call.Response = content
		c.recordCall(ctx, call, out.modelReplyMeta, err)
	}()
	if err := c.post(ctx, "/chat/completions", body, &out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("%w: empty reply", ErrUnavailable)
	}
	return out.Choices[0].Message.Content, nil
}

const describePrompt = `Describe this image for a personal photo search index. Reply with JSON:
- "caption": one or two factual sentences: who or what is shown, the setting, the activity, notable objects, colors, and time of day or season if evident.
- "tags": 8 to 15 short lowercase keywords: objects, scene, activity, mood, type of place, food, animals, type of event.
- "text": the most important legible text in the image, at most 300 characters, or an empty string.
- "kind": "photo", "screenshot", "document", or "other".
Do not guess the names of people.`

var labelsSchema = map[string]any{
	"type": "json_schema",
	"json_schema": map[string]any{
		"name": "photo", "strict": true,
		"schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"caption": map[string]any{"type": "string"},
				"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"text":    map[string]any{"type": "string"},
				"kind":    map[string]any{"type": "string", "enum": []string{"photo", "screenshot", "document", "other"}},
			},
			"required":             []string{"caption", "tags", "text", "kind"},
			"additionalProperties": false,
		},
	},
}

// Describe asks the vision model about one JPEG image.
func (c *Client) Describe(ctx context.Context, jpeg []byte) (Labels, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	msgs := []chatMessage{{Role: "user", Content: []map[string]any{
		{"type": "image_url", "image_url": map[string]string{"url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg)}},
		{"type": "text", "text": describePrompt},
	}}}
	content, err := c.chat(ctx, "describe", msgs, 1000, labelsSchema)
	if err != nil {
		return Labels{}, err
	}
	return parseLabels(content)
}

// parseLabels reads the model's JSON, tolerating a code fence around it.
func parseLabels(content string) (Labels, error) {
	s := strings.TrimSpace(content)
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var l Labels
	if err := json.Unmarshal([]byte(s), &l); err != nil {
		// A page full of text can run into the token limit and cut the reply
		// off mid-string. The caption and tags come first, so keep those.
		var ok bool
		if l, ok = salvageLabels(content); !ok {
			return Labels{}, fmt.Errorf("model reply is not the expected JSON: %s", snippet([]byte(content)))
		}
	}
	l.Caption = strings.TrimSpace(l.Caption)
	l.Text = strings.TrimSpace(l.Text)
	l.Text = truncate(l.Text, 2000)
	seen := map[string]bool{}
	tags := l.Tags[:0]
	for _, t := range l.Tags {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] || len(t) > 40 || len(tags) >= 20 {
			continue
		}
		seen[t] = true
		tags = append(tags, t)
	}
	l.Tags = tags
	if l.Caption == "" && len(l.Tags) == 0 {
		return Labels{}, errors.New("model returned no description")
	}
	return l, nil
}

// salvageLabels reads the leading fields of a JSON object that was cut off,
// stopping at the first value that is incomplete.
func salvageLabels(content string) (Labels, bool) {
	i := strings.Index(content, "{")
	if i < 0 {
		return Labels{}, false
	}
	dec := json.NewDecoder(strings.NewReader(content[i:]))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return Labels{}, false
	}
	var l Labels
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			break
		}
		var dst any
		switch key {
		case "caption":
			dst = &l.Caption
		case "tags":
			dst = &l.Tags
		case "text":
			dst = &l.Text
		case "kind":
			dst = &l.Kind
		default:
			dst = new(any)
		}
		if err := dec.Decode(dst); err != nil {
			break
		}
	}
	return l, l.Caption != ""
}

// truncate cuts s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Translate turns a query in another language into English, which is the
// language of the captions.
func (c *Client) Translate(ctx context.Context, q string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := c.chat(ctx, "translate", []chatMessage{{Role: "user", Content: "Translate this photo search query into English. Reply with the translation only, nothing else.\n\n" + q}}, 80, nil)
	if err != nil {
		return "", err
	}
	out = strings.Trim(strings.TrimSpace(out), `"'`)
	if out == "" || len(out) > 300 {
		return "", errors.New("no translation")
	}
	return out, nil
}

const sameShotPrompt = `These two photos were taken within a minute of each other. Are they retakes of the same shot: the same main subject in the same scene, differing only in pose, expression, exact framing, zoom, or orientation, so that a photo library would show just one of them? Answer no when the main subject, the people shown, or what the picture is about differs, even if the place is the same. Reply with JSON: {"same": true or false}.`

// SameShot asks the vision model whether two JPEG pictures are retakes of
// one shot.
func (c *Client) SameShot(ctx context.Context, a, b []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	picture := func(jpeg []byte) map[string]any {
		return map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg)}}
	}
	schema := map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name": "verdict", "strict": true,
			"schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"same": map[string]any{"type": "boolean"}},
				"required":   []string{"same"}, "additionalProperties": false,
			},
		},
	}
	content, err := c.chat(ctx, "compare-shots", []chatMessage{{Role: "user", Content: []map[string]any{picture(a), picture(b), {"type": "text", "text": sameShotPrompt}}}}, 20, schema)
	if err != nil {
		return false, err
	}
	s := strings.TrimSpace(content)
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var out struct {
		Same *bool `json:"same"`
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil || out.Same == nil {
		return false, fmt.Errorf("model reply is not the expected JSON: %s", snippet([]byte(content)))
	}
	return *out.Same, nil
}

const categorizePrompt = `These are tags from a personal photo library. Put each tag in exactly one category:
- "people": people and how they appear (person, family, selfie, group, child, portrait, smiling)
- "places": kinds of places and settings (city, street, restaurant, beach, museum, home, indoor, outdoor)
- "nature": landscape, plants, weather, sky, seasons, time of day
- "food": food and drink
- "animals": animals and pets
- "activities": what people do and events (hiking, travel, party, sports, concert, wedding)
- "things": objects, vehicles, clothing, furniture, buildings, colors
- "documents": documents, screenshots, text, charts, signs
- "other": anything else, including moods and photo styles
Reply with JSON: {"items": [{"tag": "...", "category": "..."}]} with one entry per tag, the tags spelled exactly as given.

Tags:
`

// Categorize sorts tags into the Categories.
func (c *Client) Categorize(ctx context.Context, tags []string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	schema := map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name": "categories", "strict": true,
			"schema": map[string]any{
				"type": "object",
				"properties": map[string]any{"items": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"tag":      map[string]any{"type": "string"},
							"category": map[string]any{"type": "string", "enum": Categories},
						},
						"required": []string{"tag", "category"}, "additionalProperties": false,
					},
				}},
				"required": []string{"items"}, "additionalProperties": false,
			},
		},
	}
	content, err := c.chat(ctx, "categorize", []chatMessage{{Role: "user", Content: categorizePrompt + strings.Join(tags, "\n")}}, 30*len(tags)+200, schema)
	if err != nil {
		return nil, err
	}
	s := strings.TrimSpace(content)
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var out struct {
		Items []struct {
			Tag      string `json:"tag"`
			Category string `json:"category"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("model reply is not the expected JSON: %s", snippet([]byte(content)))
	}
	cats := make(map[string]string, len(out.Items))
	for _, it := range out.Items {
		cats[strings.ToLower(strings.TrimSpace(it.Tag))] = it.Category
	}
	return cats, nil
}

// Embedding prefixes: nomic-embed models are trained with task prefixes and
// rank noticeably worse without them.
func (c *Client) prefixes() (doc, query string) {
	if strings.Contains(strings.ToLower(c.EmbedModel), "nomic") {
		return "search_document: ", "search_query: "
	}
	return "", ""
}

// EmbedDocs embeds texts to be searched; EmbedQuery embeds a query.
func (c *Client) EmbedDocs(ctx context.Context, texts []string) ([][]float32, error) {
	p, _ := c.prefixes()
	return c.embed(ctx, "embed-documents", p, texts)
}

// EmbedQueries embeds several search queries at once.
func (c *Client) EmbedQueries(ctx context.Context, qs []string) ([][]float32, error) {
	_, prefix := c.prefixes()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.embed(ctx, "embed-query", prefix, qs)
}

// EmbedQuery embeds one search query.
func (c *Client) EmbedQuery(ctx context.Context, q string) ([]float32, error) {
	_, p := c.prefixes()
	vs, err := c.embed(ctx, "embed-query", p, []string{q})
	if err != nil {
		return nil, err
	}
	return vs[0], nil
}

func (c *Client) embed(ctx context.Context, operation, prefix string, texts []string) (vectors [][]float32, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	call := ModelCall{At: time.Now().UTC(), Operation: operation, Model: c.EmbedModel}
	in := make([]string, len(texts))
	for i, t := range texts {
		in[i] = prefix + t
		call.Estimated += int64((utf8.RuneCountInString(in[i]) + 3) / 4)
	}
	var out struct {
		modelReplyMeta
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	defer func() { c.recordCall(ctx, call, out.modelReplyMeta, err) }()
	if err := c.post(ctx, "/embeddings", map[string]any{"model": c.EmbedModel, "input": in}, &out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("%w: asked for %d embeddings, got %d", ErrUnavailable, len(texts), len(out.Data))
	}
	vs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vs) || len(d.Embedding) == 0 {
			return nil, fmt.Errorf("%w: malformed embedding reply", ErrUnavailable)
		}
		if d.Index == 0 {
			dim := len(d.Embedding)
			preview, _ := json.Marshal(d.Embedding[:min(6, dim)])
			vectors := "vectors"
			if len(out.Data) == 1 {
				vectors = "vector"
			}
			call.Response = fmt.Sprintf("%d %s · %d dimensions\nFirst %d values of vector 1: %s", len(out.Data), vectors, dim, min(6, dim), preview)
		}
		vs[d.Index] = normalize(d.Embedding)
	}
	for _, v := range vs {
		if v == nil {
			return nil, fmt.Errorf("%w: malformed embedding reply", ErrUnavailable)
		}
	}
	return vs, nil
}
