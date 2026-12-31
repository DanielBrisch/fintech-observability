package main

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func at(seconds int) time.Time {
	return time.Unix(int64(seconds), 0)
}

func TestIncidentRampsUpLastsAndEnds(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	faults := newInjector(false, at(0))
	faults.trigger(findIncident("slow-spi"), at(0))

	if c, _ := faults.advance(at(1), rng); c.spiSlowness >= 2 {
		t.Errorf("after 1 s the slowness is already %v", c.spiSlowness)
	}
	if c, _ := faults.advance(at(100), rng); c.spiSlowness != 16 {
		t.Errorf("after 100 s the slowness is %v, want 16", c.spiSlowness)
	}
	if c, active := faults.advance(at(240), rng); c.spiSlowness != 1 || active != nil {
		t.Errorf("after 4 min the slowness is %v and the active incident is %v", c.spiSlowness, active)
	}
}

func TestStoppingAnIncidentStillRampsDown(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	faults := newInjector(false, at(0))
	faults.trigger(findIncident("card-network-down"), at(0))
	faults.stop(at(60))

	if c, _ := faults.advance(at(70), rng); c.cardNetworkFailures < 0.3 {
		t.Errorf("10 s after stopping, the failure rate is already %v", c.cardNetworkFailures)
	}
	if _, active := faults.advance(at(80), rng); active != nil {
		t.Errorf("%s is still active 20 s after stopping", active.Name)
	}
}

func TestAutomaticModeNeverRepeatsAnIncidentInARow(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 7))
	faults := newInjector(true, at(0))
	seen, total := map[*incident]bool{}, 0
	var current, previous *incident
	for second := range 36_000 {
		_, active := faults.advance(at(second), rng)
		if active == current {
			continue
		}
		if current = active; active == nil {
			continue
		}
		if active == previous {
			t.Fatalf("%s ran twice in a row", active.Name)
		}
		previous, seen[active] = active, true
		total++
	}
	if total < 40 || len(seen) != len(incidents) {
		t.Errorf("%d incidents of %d kinds in 10 h", total, len(seen))
	}
}

func TestControlAPI(t *testing.T) {
	server := httptest.NewServer(controlHandler(newInjector(false, wallClock())))
	defer server.Close()

	for _, step := range []struct {
		method, path string
		status       int
		active       any
		automatic    any
	}{
		{"GET", "/incidents", http.StatusOK, nil, false},
		{"POST", "/incidents/slow-spi", http.StatusOK, "slow-spi", false},
		{"POST", "/incidents/automatic", http.StatusOK, "slow-spi", true},
		{"POST", "/incidents/stop", http.StatusOK, "slow-spi", true},
		{"POST", "/incidents/unknown", http.StatusNotFound, nil, nil},
	} {
		request, err := http.NewRequest(step.method, server.URL+step.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var body object
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatalf("%s %s: %v", step.method, step.path, err)
		}
		response.Body.Close()
		if response.StatusCode != step.status || body["active"] != step.active || body["automatic"] != step.automatic {
			t.Errorf("%s %s: got %d %v", step.method, step.path, response.StatusCode, body)
		}
	}
}
