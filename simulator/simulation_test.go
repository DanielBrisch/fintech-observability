package main

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestTrafficMissedDuringAPauseIsSkipped(t *testing.T) {
	afterSleep := at(8 * 3600)
	if got := catchUp(at(1), afterSleep); !got.Equal(afterSleep.Add(-maxCatchUp)) {
		t.Errorf("resumed from %v", got)
	}
	if got := catchUp(at(1), at(2)); !got.Equal(at(1)) {
		t.Errorf("skipped traffic without a pause: %v", got)
	}
}

func TestPoissonMatchesTheMean(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 9))
	for _, mean := range []float64{0.5, 4.5, 36} {
		sum := 0
		for range 4000 {
			sum += poisson(mean, rng)
		}
		if measured := float64(sum) / 4000; math.Abs(measured-mean) > mean*0.05 {
			t.Errorf("got a mean of %v, want %v", measured, mean)
		}
	}
}

func TestExporterSendsValidOTLP(t *testing.T) {
	type value struct {
		StringValue *string  `json:"stringValue"`
		IntValue    *string  `json:"intValue"`
		DoubleValue *float64 `json:"doubleValue"`
	}
	type keyValue struct {
		Key   string `json:"key"`
		Value value  `json:"value"`
	}
	type resource struct {
		Attributes []keyValue `json:"attributes"`
	}
	var traces struct {
		ResourceSpans []struct {
			Resource   resource `json:"resource"`
			ScopeSpans []struct {
				Spans []struct {
					TraceID    string     `json:"traceId"`
					SpanID     string     `json:"spanId"`
					Attributes []keyValue `json:"attributes"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	var metrics struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name      string `json:"name"`
					Histogram *struct {
						DataPoints []struct {
							Count        string   `json:"count"`
							BucketCounts []string `json:"bucketCounts"`
							Exemplars    []object `json:"exemplars"`
						} `json:"dataPoints"`
					} `json:"histogram"`
				} `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	received := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		received[r.URL.Path]++
		var target any = &object{}
		switch r.URL.Path {
		case "/v1/traces":
			target = &traces
		case "/v1/metrics":
			target = &metrics
		}
		if err := json.NewDecoder(r.Body).Decode(target); err != nil {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
	}))
	defer server.Close()

	start := at(1_000_000)
	sim := newSimulation(newInjector(false, start), newExporter(server.URL), start)
	for elapsed := tick; elapsed <= 15*time.Second; elapsed += tick {
		sim.step(start.Add(elapsed))
	}

	if received["/v1/traces"] == 0 || received["/v1/logs"] == 0 || received["/v1/metrics"] != 1 {
		t.Fatalf("unexpected requests: %v", received)
	}
	for _, r := range traces.ResourceSpans {
		if name := r.Resource.Attributes[0]; name.Key != "service.name" || name.Value.StringValue == nil {
			t.Errorf("the resource does not start with service.name: %v", name)
		}
		for _, s := range r.ScopeSpans[0].Spans {
			if len(s.TraceID) != 32 || len(s.SpanID) != 16 {
				t.Errorf("malformed IDs: %q and %q", s.TraceID, s.SpanID)
			}
			for _, a := range s.Attributes {
				if a.Key == "http.response.status_code" && a.Value.IntValue == nil {
					t.Errorf("%s is not an integer", a.Key)
				}
			}
		}
	}
	histograms := 0
	for _, r := range metrics.ResourceMetrics {
		for _, m := range r.ScopeMetrics[0].Metrics {
			if m.Histogram == nil {
				continue
			}
			for _, p := range m.Histogram.DataPoints {
				histograms++
				sum := 0
				for _, bucket := range p.BucketCounts {
					n, _ := strconv.Atoi(bucket)
					sum += n
				}
				if strconv.Itoa(sum) != p.Count || len(p.BucketCounts) != len(bounds)+1 || len(p.Exemplars) == 0 {
					t.Errorf("%s: inconsistent histogram: %+v", m.Name, p)
				}
			}
		}
	}
	if histograms == 0 {
		t.Error("no histogram was sent")
	}
}
