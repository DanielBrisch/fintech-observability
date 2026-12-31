package main

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func playMany(requests int, name string) []event {
	c := normalConditions()
	if active := findIncident(name); active != nil {
		active.apply(&c, 1)
	}
	rng := rand.New(rand.NewPCG(4, 2))
	var events []event
	for i := range requests {
		request := newScene(time.Unix(int64(i+1), 0), c, rng)
		request.play()
		events = append(events, request.events...)
	}
	return events
}

func spansByContext(t *testing.T, events []event) map[spanContext]*span {
	t.Helper()
	spans := map[spanContext]*span{}
	for _, e := range events {
		if s, ok := e.item.(*span); ok {
			if spans[s.context] != nil {
				t.Fatalf("repeated span ID on %s", s.name)
			}
			spans[s.context] = s
		}
	}
	return spans
}

func shareByStatus(events []event) map[string]float64 {
	total, shares := 0.0, map[string]float64{}
	for _, e := range events {
		if s, ok := e.item.(sample); ok && s.series.instrument == transactions {
			total += s.value
			shares[s.series.labels[1].value] += s.value
		}
	}
	for status := range shares {
		shares[status] /= total
	}
	return shares
}

func TestEverySpanFitsInsideItsParent(t *testing.T) {
	spans := spansByContext(t, playMany(500, "pool-exhausted"))
	roots := 0
	for _, child := range spans {
		if child.end.Before(child.start) {
			t.Errorf("%s ends before it starts", child.name)
		}
		if child.parent == 0 {
			roots++
			continue
		}
		parent := spans[spanContext{child.context.trace, child.parent}]
		if parent == nil {
			t.Fatalf("%s has no parent", child.name)
		}
		if child.start.Before(parent.start) || child.kind != kindConsumer && child.end.After(parent.end) {
			t.Errorf("%s does not fit inside %s", child.name, parent.name)
		}
	}
	if roots != 500 {
		t.Errorf("got %d root spans, want one per request (500)", roots)
	}
}

func TestEveryLogPointsToAnExistingSpan(t *testing.T) {
	events := playMany(300, "slow-spi")
	spans := spansByContext(t, events)
	for _, e := range events {
		if l, ok := e.item.(*logRecord); ok && spans[l.context] == nil {
			t.Errorf("no span for %q", l.text)
		}
	}
}

func TestMostPaymentsAreApprovedInNormalConditions(t *testing.T) {
	shares := shareByStatus(playMany(20_000, ""))
	if shares[approved] < 0.88 || shares[approved] > 0.95 || shares[failed] > 0.003 {
		t.Errorf("unexpected shares: %v", shares)
	}
}

func TestEachIncidentAffectsPayments(t *testing.T) {
	for _, name := range []string{"slow-spi", "pool-exhausted", "card-network-down"} {
		if shares := shareByStatus(playMany(8_000, name)); shares[failed] < 0.12 {
			t.Errorf("%s: only %.1f%% of payments failed", name, 100*shares[failed])
		}
	}
	if shares := shareByStatus(playMany(8_000, "fraud-threshold-too-low")); shares[approved] > 0.72 || shares[failed] > 0.005 {
		t.Errorf("fraud-threshold-too-low: unexpected shares: %v", shares)
	}
}

func TestLeakedCPFIsWellFormedButInvalid(t *testing.T) {
	s := newScene(time.Unix(0, 0), normalConditions(), rand.New(rand.NewPCG(3, 3)))
	for range 200 {
		cpf := s.invalidCPF()
		var digits []int
		for _, r := range strings.NewReplacer(".", "", "-", "").Replace(cpf) {
			digits = append(digits, int(r-'0'))
		}
		if len(cpf) != 14 || len(digits) != 11 {
			t.Fatalf("malformed CPF: %s", cpf)
		}
		if digits[10] == cpfCheckDigit(digits[:10]) {
			t.Fatalf("%s is a valid CPF", cpf)
		}
	}
}

func TestFormatBRL(t *testing.T) {
	for amount, want := range map[float64]string{0.99: "R$0.99", 1234.5: "R$1,234.50", 50_000: "R$50,000.00", 1_234_567: "R$1,234,567.00"} {
		if got := formatBRL(amount); got != want {
			t.Errorf("formatBRL(%v) = %s, want %s", amount, got, want)
		}
	}
}
