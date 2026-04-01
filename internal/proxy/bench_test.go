// Latency benchmark: proxy overhead target < 10ms (API-5)
//
// Run with:
//
//	go test -bench=. -benchmem -benchtime=5s ./internal/proxy/
//	go test -run=TestProxyOverheadUnder10ms -v ./internal/proxy/
//
// The fake upstream responds in-process (~0µs), so all measured latency is
// pure proxy overhead: auth, route, rules eval, rewrite, response copy, audit.
package proxy_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peiment/peiment/internal/audit"
	"github.com/peiment/peiment/internal/proxy"
	"github.com/peiment/peiment/internal/rules"
)

// ── Fake plugin ───────────────────────────────────────────────────────────────

type fakePlugin struct{ baseURL string }

func (f *fakePlugin) Name() string    { return "fake" }
func (f *fakePlugin) Version() string { return "1.0.0" }
func (f *fakePlugin) Validate(_ proxy.PluginConfig) error { return nil }
func (f *fakePlugin) Start(_ context.Context, cfg proxy.PluginConfig) error {
	f.baseURL = cfg.BaseURL
	return nil
}
func (f *fakePlugin) Stop(_ context.Context) error { return nil }
func (f *fakePlugin) Endpoints() []proxy.EndpointDef {
	return []proxy.EndpointDef{
		{Method: "POST", Pattern: "/v1/charges", RiskLevel: proxy.RiskLevelWrite, Description: "Create charge"},
		{Method: "GET", Pattern: "/v1/charges/:id", RiskLevel: proxy.RiskLevelRead, Description: "Retrieve charge"},
	}
}
func (f *fakePlugin) RewriteRequest(_ context.Context, req *proxy.ProxyRequest) (*proxy.ProxyRequest, error) {
	r := req.Request.Clone(req.Request.Context())
	r.URL.Scheme = "http"
	r.URL.Host = strings.TrimPrefix(f.baseURL, "http://")
	req2 := *req
	req2.Request = r
	return &req2, nil
}
func (f *fakePlugin) ExtractMetadata(_ context.Context, _ *proxy.ProxyRequest, _ *proxy.ProxyResponse) proxy.PaymentMetadata {
	return proxy.PaymentMetadata{}
}

// ── Test infrastructure ───────────────────────────────────────────────────────

func newBenchServer(t testing.TB, numRules int) *proxy.Server {
	t.Helper()

	// Fast in-process upstream.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"ch_test","object":"charge"}`))
	}))
	t.Cleanup(upstream.Close)

	plugin := &fakePlugin{baseURL: upstream.URL}
	if err := plugin.Start(context.Background(), proxy.PluginConfig{BaseURL: upstream.URL}); err != nil {
		t.Fatal(err)
	}

	router := proxy.NewRouter(
		map[string]proxy.Plugin{"fake": plugin},
		map[string]string{"fake": upstream.URL},
	)

	// Build rule list: (numRules-1) non-matching denies + 1 explicit allow at end.
	ruleList := make([]rules.Rule, 0, numRules+1)
	for i := 0; i < numRules; i++ {
		ruleList = append(ruleList, rules.Rule{
			ID:              fmt.Sprintf("rule-%d", i),
			OwnerID:         "owner-bench",
			PluginName:      "fake",
			EndpointPattern: fmt.Sprintf("/v1/not-matched-%d", i),
			Type:            rules.RuleTypeDeny,
			Priority:        i,
			Enabled:         true,
		})
	}
	ruleList = append(ruleList, rules.Rule{
		ID:       "allow-all",
		OwnerID:  "owner-bench",
		Type:     rules.RuleTypeAllow,
		Priority: 9999,
		Enabled:  true,
	})

	cache := rules.NewCache(5*time.Minute, func(_ context.Context, _ string) ([]rules.Rule, error) {
		return ruleList, nil
	})
	engine := rules.NewEngine(cache)

	// Null audit writer — we measure proxy overhead, not audit I/O.
	writer := audit.NewWriter(
		func(_ context.Context, _ []audit.Event) error { return nil },
		65536, 1000, 10*time.Millisecond,
	)
	t.Cleanup(writer.Stop)

	srv := proxy.NewServer(proxy.ServerConfig{
		Addr:        ":0",
		Router:      router,
		RulesEngine: engine,
		AuditWriter: writer,
		AgentResolver: func(_ context.Context, _ string) (string, string, error) {
			return "agent-bench", "owner-bench", nil
		},
	})
	return srv
}

func sendRequest(handler http.Handler) {
	r := httptest.NewRequest("POST", "/v1/charges", strings.NewReader(`{"amount":1000,"currency":"usd"}`))
	r.Header.Set("Authorization", "Bearer bench-token")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
}

// ── Benchmarks ────────────────────────────────────────────────────────────────

func BenchmarkProxyOverhead_NoRules(b *testing.B) {
	h := newBenchServer(b, 0).Handler()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sendRequest(h)
	}
}

func BenchmarkProxyOverhead_1Rule(b *testing.B) {
	h := newBenchServer(b, 1).Handler()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sendRequest(h)
	}
}

func BenchmarkProxyOverhead_10Rules(b *testing.B) {
	h := newBenchServer(b, 10).Handler()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sendRequest(h)
	}
}

func BenchmarkProxyOverhead_100Rules(b *testing.B) {
	h := newBenchServer(b, 100).Handler()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sendRequest(h)
	}
}

func BenchmarkProxyConcurrent_10(b *testing.B) {
	h := newBenchServer(b, 5).Handler()
	b.SetParallelism(10)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			sendRequest(h)
		}
	})
}

func BenchmarkProxyConcurrent_50(b *testing.B) {
	h := newBenchServer(b, 5).Handler()
	b.SetParallelism(50)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			sendRequest(h)
		}
	})
}

func BenchmarkProxyConcurrent_100(b *testing.B) {
	h := newBenchServer(b, 5).Handler()
	b.SetParallelism(100)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			sendRequest(h)
		}
	})
}

// ── Latency SLO test ──────────────────────────────────────────────────────────

// TestProxyOverheadUnder10ms verifies p99 proxy overhead is under the 10ms SLO
// for 10 / 50 / 100 concurrent callers with 5 rules loaded.
// The upstream is in-process so all latency is proxy overhead.
func TestProxyOverheadUnder10ms(t *testing.T) {
	const (
		iterations = 3000
		numRules   = 5
		slo        = 10 * time.Millisecond
	)

	for _, concurrency := range []int{10, 50, 100} {
		concurrency := concurrency
		t.Run(fmt.Sprintf("concurrency_%d", concurrency), func(t *testing.T) {
			handler := newBenchServer(t, numRules).Handler()

			latencies := make([]time.Duration, 0, iterations)
			var mu sync.Mutex
			var wg sync.WaitGroup
			sem := make(chan struct{}, concurrency)

			for i := 0; i < iterations; i++ {
				wg.Add(1)
				sem <- struct{}{}
				go func() {
					defer func() {
						<-sem
						wg.Done()
					}()
					start := time.Now()
					sendRequest(handler)
					d := time.Since(start)
					mu.Lock()
					latencies = append(latencies, d)
					mu.Unlock()
				}()
			}
			wg.Wait()

			sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
			p50 := latencies[len(latencies)*50/100]
			p99 := latencies[len(latencies)*99/100]
			pMax := latencies[len(latencies)-1]

			t.Logf("concurrency=%d  n=%d  p50=%v  p99=%v  max=%v",
				concurrency, len(latencies), p50, p99, pMax)

			if p99 > slo {
				t.Errorf("p99 %v exceeds %v SLO at concurrency=%d", p99, slo, concurrency)
			}
		})
	}
}
