package search

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestModelUsageAcrossRequestsAndRestarts(t *testing.T) {
	var chats, embeds atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		if chats.Add(1) == 1 {
			http.Error(w, "unsupported reasoning_effort", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"model":"chat-served","usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23},"stats":{"tokens_per_second":12,"time_to_first_token":0.25},"choices":[{"message":{"content":"yellow bicycle"}}]}`)
	})
	mux.HandleFunc("POST /v1/embeddings", func(w http.ResponseWriter, _ *http.Request) {
		switch embeds.Add(1) {
		case 1:
			fmt.Fprint(w, `{"usage":{"prompt_tokens":0,"total_tokens":0},"data":[{"index":1,"embedding":[3,4]},{"index":0,"embedding":[4,3]}]}`)
		case 2:
			fmt.Fprint(w, `{"usage":{"prompt_tokens":8},"data":[{"index":0,"embedding":[4,3]}]}`)
		default:
			http.Error(w, "offline", http.StatusServiceUnavailable)
		}
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	path := filepath.Join(t.TempDir(), "index.db")
	idx, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	client := Client{Endpoint: ts.URL, VisionModel: "chat", EmbedModel: "nomic", UsageIndex: idx}
	ctx, trace := TraceModelCalls(context.Background())
	if got, err := client.Translate(ctx, "test"); err != nil || got != "yellow bicycle" {
		t.Fatalf("translate %q, %v", got, err)
	}
	// A background indexer uses a separate context from the search request.
	if _, err := client.EmbedDocs(context.Background(), []string{"abcd", "efgh"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.EmbedQuery(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.EmbedQuery(ctx, "fail"); err == nil {
		t.Fatal("expected failure")
	}
	calls := trace.Calls()
	if len(calls) != 4 || calls[0].Failure == "" || calls[1].Model != "chat-served" || calls[1].Response != "yellow bicycle" ||
		tokenValue(calls[1].Total) != 23 || calls[1].FirstTokenMS == nil || *calls[1].FirstTokenMS != 250 || calls[1].TokensPerSecond != 12 ||
		tokenValue(calls[2].Total) != 8 || calls[2].Estimated != 0 || calls[3].Failure == "" || calls[3].Estimated != 0 {
		t.Fatalf("query calls %+v", calls)
	}
	before, err := idx.ModelUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Recent) != 5 || before.Since == nil {
		t.Fatalf("report %+v", before)
	}
	doc := before.Recent[2]
	if doc.Workload != "indexing" || doc.Estimated != 12 || doc.Total != nil || doc.Input != nil || !strings.Contains(doc.Response, "[4,3]") {
		t.Fatalf("embedding call %+v", doc)
	}
	for i := 0; i < 22; i++ {
		if _, err := client.Translate(context.Background(), "test"); err != nil {
			t.Fatal(err)
		}
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	report, err := again.ModelUsage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Recent) != 21 || !before.Since.Equal(*report.Since) {
		t.Fatalf("retained responses %d, since %v", len(report.Recent), report.Since)
	}
	var requests, totals, estimates, failed, reported int64
	for _, row := range report.Totals {
		requests += row.Calls
		totals += row.Total
		estimates += row.Estimated
		failed += row.Failed
		reported += row.Reported
	}
	if requests != 27 || totals != 23*23+8 || estimates != 12 || failed != 2 || reported != 24 {
		t.Fatalf("totals %+v", report.Totals)
	}
}

func TestChatWithoutUsageKeepsResponseSeparate(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"stats":"unsupported","usage":{},"choices":[{"message":{"content":"%s"}}]}`, strings.Repeat("é", 2100))
	}))
	defer ts.Close()
	ctx, trace := TraceModelCalls(context.Background())
	c := &Client{Endpoint: ts.URL}
	reply, err := c.chat(ctx, "interpret", nil, 50, nil)
	if err != nil || len(reply) != 4200 {
		t.Fatalf("original reply length %d, %v", len(reply), err)
	}
	call := trace.Calls()[0]
	if !call.Truncated || len(call.Response) != 4096 || call.Total != nil || call.Estimated != 0 {
		t.Fatalf("response preview: %d bytes, truncated %v, total %v", len(call.Response), call.Truncated, call.Total)
	}
}
