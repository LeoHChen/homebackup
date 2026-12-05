package search

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// ModelCall describes one HTTP attempt, including a retry or a failed call.
type ModelCall struct {
	At              time.Time `json:"at"`
	Workload        string    `json:"workload"`
	Operation       string    `json:"operation"`
	Model           string    `json:"model"`
	DurationMS      int64     `json:"durationMs"`
	TokensPerSecond float64   `json:"tokensPerSecond,omitempty"`
	FirstTokenMS    *float64  `json:"firstTokenMs,omitempty"`
	Input           *int64    `json:"inputTokens,omitempty"`
	Output          *int64    `json:"outputTokens,omitempty"`
	Total           *int64    `json:"totalTokens,omitempty"`
	Estimated       int64     `json:"estimatedInputTokens,omitempty"`
	Response        string    `json:"response,omitempty"`
	Truncated       bool      `json:"truncated,omitempty"`
	Failure         string    `json:"failure,omitempty"`
}

// Telemetry is optional and provider-specific. Decode it separately so
// an unfamiliar stats format cannot break an otherwise valid model reply.
type modelReplyMeta struct {
	Model string          `json:"model"`
	Stats json.RawMessage `json:"stats"`
	Usage json.RawMessage `json:"usage"`
}

type traceKey struct{}
type ModelTrace struct {
	mu    sync.Mutex
	calls []ModelCall
}

func TraceModelCalls(ctx context.Context) (context.Context, *ModelTrace) {
	t := &ModelTrace{calls: []ModelCall{}}
	return context.WithValue(ctx, traceKey{}, t), t
}

func (t *ModelTrace) Calls() []ModelCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]ModelCall{}, t.calls...)
}

func (call *ModelCall) readUsage(meta modelReplyMeta) {
	var stats struct {
		TokensPerSecond   float64  `json:"tokens_per_second"`
		FirstTokenSeconds *float64 `json:"time_to_first_token"`
	}
	if len(meta.Stats) > 0 && json.Unmarshal(meta.Stats, &stats) == nil {
		call.TokensPerSecond = stats.TokensPerSecond
		if seconds := stats.FirstTokenSeconds; seconds != nil {
			ms := *seconds * 1000
			call.FirstTokenMS = &ms
		}
	}
	var tokens struct {
		Input  *int64 `json:"prompt_tokens"`
		Output *int64 `json:"completion_tokens"`
		Total  *int64 `json:"total_tokens"`
	}
	if len(meta.Usage) > 0 && json.Unmarshal(meta.Usage, &tokens) == nil {
		call.Input, call.Output, call.Total = tokens.Input, tokens.Output, tokens.Total
	}
	if call.Estimated > 0 {
		// Embeddings consume only input tokens. Either positive count is enough.
		if tokenValue(call.Input) > 0 || tokenValue(call.Total) > 0 {
			call.Estimated = 0
			if tokenValue(call.Input) <= 0 {
				call.Input = call.Total
			}
			if tokenValue(call.Total) <= 0 {
				call.Total = call.Input
			}
		} else {
			// Some servers report zero even for a nonempty embedding input.
			call.Input, call.Total = nil, nil
		}
	}
	if call.Total == nil && call.Input != nil && call.Output != nil {
		total := *call.Input + *call.Output
		call.Total = &total
	}
}

func (c *Client) recordCall(ctx context.Context, call ModelCall, meta modelReplyMeta, err error) {
	call.DurationMS = time.Since(call.At).Milliseconds()
	if meta.Model != "" {
		call.Model = meta.Model
	}
	call.readUsage(meta)
	if err != nil {
		call.Estimated = 0 // The server may never have processed this input.
		switch {
		case errors.Is(err, context.Canceled):
			call.Failure = "Request canceled"
		case errors.Is(err, context.DeadlineExceeded):
			call.Failure = "Request timed out"
		default:
			call.Failure = "Model request failed"
		}
	}
	switch call.Operation {
	case "interpret", "translate", "embed-query":
		call.Workload = "search"
	default:
		call.Workload = "indexing"
	}
	const maxResponse = 4096
	if len(call.Response) > maxResponse {
		call.Response = truncate(call.Response, maxResponse)
		call.Truncated = true
	}
	if t, ok := ctx.Value(traceKey{}).(*ModelTrace); ok {
		t.mu.Lock()
		t.calls = append(t.calls, call)
		t.mu.Unlock()
	}
	if c.UsageIndex == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := c.UsageIndex.recordUsage(writeCtx, call); err != nil {
		slog.Warn("could not save model usage", "err", err)
	}
}

// The totals survive restarts. Only the latest responses in each workload are retained.
const modelUsageSchema = `
CREATE TABLE IF NOT EXISTS model_usage (
	workload TEXT NOT NULL, operation TEXT NOT NULL, model TEXT NOT NULL,
	first_at INTEGER NOT NULL, calls INTEGER NOT NULL, failed INTEGER NOT NULL,
	reported INTEGER NOT NULL, input_calls INTEGER NOT NULL, output_calls INTEGER NOT NULL, input INTEGER NOT NULL, output INTEGER NOT NULL, total INTEGER NOT NULL,
	estimated INTEGER NOT NULL, duration_ms INTEGER NOT NULL,
	PRIMARY KEY(workload,operation,model)
);
CREATE TABLE IF NOT EXISTS model_recent (
	id INTEGER PRIMARY KEY, workload TEXT NOT NULL, event TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS model_recent_workload ON model_recent(workload,id);
`

func tokenValue(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

func (ix *Index) recordUsage(ctx context.Context, c ModelCall) error {
	event, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO model_usage
		(workload, operation, model, first_at, calls, failed, reported, input_calls, output_calls, input, output, total, estimated, duration_ms)
		VALUES(?,?,?,?,1,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(workload,operation,model) DO UPDATE SET
		first_at=min(first_at,excluded.first_at), calls=calls+1, failed=failed+excluded.failed,
		reported=reported+excluded.reported, input_calls=input_calls+excluded.input_calls, output_calls=output_calls+excluded.output_calls,
		input=input+excluded.input, output=output+excluded.output,
		total=total+excluded.total, estimated=estimated+excluded.estimated, duration_ms=duration_ms+excluded.duration_ms`,
		c.Workload, c.Operation, c.Model, c.At.UnixMilli(), c.Failure != "", c.Total != nil, c.Input != nil, c.Output != nil,
		tokenValue(c.Input), tokenValue(c.Output), tokenValue(c.Total), c.Estimated, c.DurationMS)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_recent(workload,event) VALUES(?,?)`, c.Workload, string(event)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM model_recent WHERE workload=? AND id<=(
		SELECT id FROM model_recent WHERE workload=? ORDER BY id DESC LIMIT 1 OFFSET 20)`, c.Workload, c.Workload); err != nil {
		return err
	}
	return tx.Commit()
}

type ModelTotals struct {
	InputCalls  int64  `json:"inputCalls"`
	OutputCalls int64  `json:"outputCalls"`
	Workload    string `json:"workload"`
	Operation   string `json:"operation"`
	Model       string `json:"model"`
	Calls       int64  `json:"calls"`
	Failed      int64  `json:"failed"`
	Reported    int64  `json:"reportedCalls"`
	Input       int64  `json:"inputTokens"`
	Output      int64  `json:"outputTokens"`
	Total       int64  `json:"totalTokens"`
	Estimated   int64  `json:"estimatedInputTokens"`
	DurationMS  int64  `json:"durationMs"`
}

type UsageReport struct {
	Since  *time.Time    `json:"since,omitempty"`
	Totals []ModelTotals `json:"totals"`
	Recent []ModelCall   `json:"recent"`
}

func (ix *Index) ModelUsage(ctx context.Context) (UsageReport, error) {
	rep := UsageReport{Totals: []ModelTotals{}, Recent: []ModelCall{}}
	tx, err := ix.rd.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT workload,operation,model,first_at,calls,failed,reported,input_calls,output_calls,input,output,total,estimated,duration_ms
		FROM model_usage ORDER BY workload,operation,model`)
	if err != nil {
		return rep, err
	}
	defer rows.Close()
	for rows.Next() {
		var t ModelTotals
		var at int64
		if err := rows.Scan(&t.Workload, &t.Operation, &t.Model, &at, &t.Calls, &t.Failed, &t.Reported, &t.InputCalls, &t.OutputCalls, &t.Input, &t.Output, &t.Total, &t.Estimated, &t.DurationMS); err != nil {
			return rep, err
		}
		if rep.Since == nil || at < rep.Since.UnixMilli() {
			since := time.UnixMilli(at).UTC()
			rep.Since = &since
		}
		rep.Totals = append(rep.Totals, t)
	}
	if err = rows.Err(); err != nil {
		return rep, err
	}
	recent, err := tx.QueryContext(ctx, `SELECT event FROM model_recent ORDER BY id DESC`)
	if err != nil {
		return rep, err
	}
	defer recent.Close()
	for recent.Next() {
		var raw []byte
		var call ModelCall
		if err := recent.Scan(&raw); err != nil {
			return rep, err
		}
		if err := json.Unmarshal(raw, &call); err != nil {
			return rep, err
		}
		rep.Recent = append(rep.Recent, call)
	}
	return rep, recent.Err()
}
