package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"time"
)

const (
	tick                   = 500 * time.Millisecond
	metricsInterval        = 10 * time.Second
	maxCatchUp             = 5 * time.Second
	requestsPerSecond      = 9.0
	notificationsPerSecond = 12.0
	poolSize               = 20.0
)

type release struct {
	version string
	since   time.Time
}

type simulation struct {
	faults      *injector
	exporter    *exporter
	rng         *rand.Rand
	totals      totals
	releases    map[service]release
	pending     []event
	queue       float64
	last        time.Time
	nextMetrics time.Time
}

func newSimulation(faults *injector, exporter *exporter, now time.Time) *simulation {
	releases := map[service]release{}
	for svc := apiGateway; svc <= simulator; svc++ {
		releases[svc] = release{"1.8.0", now}
	}
	releases[fraudCheck] = release{stableFraudVersion, now}
	return &simulation{
		faults:      faults,
		exporter:    exporter,
		rng:         rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())),
		totals:      newTotals(),
		releases:    releases,
		last:        now,
		nextMetrics: now.Add(metricsInterval),
	}
}

func (s *simulation) step(now time.Time) {
	last := catchUp(s.last, now)
	elapsed := max(now.Sub(last), 0)
	conditions, active := s.faults.advance(now, s.rng)
	conditions.queueDelay += s.queue / notificationsPerSecond

	if running := s.releases[fraudCheck]; conditions.fraudVersion != running.version {
		s.pending = append(s.pending, event{now, deployLog(running.version, conditions.fraudVersion, now)})
		s.totals.forget(fraudCheck)
		s.releases[fraudCheck] = release{conditions.fraudVersion, now}
	}

	load := conditions.traffic * (1 + 0.2*math.Sin(2*math.Pi*float64(now.Unix())/1200))
	published := 0.0
	for range poisson(requestsPerSecond*load*elapsed.Seconds(), s.rng) {
		arrival := last.Add(time.Duration(s.rng.Float64() * float64(elapsed)))
		request := newScene(arrival, conditions, s.rng)
		if request.play() {
			published++
		}
		s.pending = append(s.pending, request.events...)
	}
	s.queue = max(0, s.queue+published-notificationsPerSecond*elapsed.Seconds())

	s.deliver(now)
	if !now.Before(s.nextMetrics) {
		s.nextMetrics = now.Add(metricsInterval)
		s.exporter.metrics(&s.totals, s.gauges(conditions, active, load, now), s.releases, now)
	}
	s.last = now
}

func (s *simulation) deliver(now time.Time) {
	slices.SortStableFunc(s.pending, func(a, b event) int { return a.at.Compare(b.at) })
	due := sort.Search(len(s.pending), func(i int) bool { return s.pending[i].at.After(now) })

	var spans []*span
	var logs []*logRecord
	for _, e := range s.pending[:due] {
		switch item := e.item.(type) {
		case *span:
			spans = append(spans, item)
		case *logRecord:
			logs = append(logs, item)
		case sample:
			s.totals.add(item)
		case observation:
			s.totals.observe(item)
		}
	}
	s.pending = slices.Delete(s.pending, 0, due)
	s.exporter.spans(spans, s.releases)
	s.exporter.logs(logs, s.releases)
}

func (s *simulation) gauges(c conditions, active *incident, load float64, now time.Time) []sample {
	var gauges []sample
	read := func(from source, of *instrument, value float64, tags ...label) {
		gauge := sample{series{source: from, instrument: of}, value}
		copy(gauge.series.labels[:], tags)
		gauges = append(gauges, gauge)
	}

	for svc := apiGateway; svc <= notifications; svc++ {
		for replica := range replicas {
			from := source{svc, replica}
			read(from, cpuUtilization, min(0.97, (0.06+0.16*load)*(0.9+0.2*s.rng.Float64())))

			cycle := int64(90 + 17*int(svc) + 31*replica)
			filling := float64(now.Unix()%cycle) / float64(cycle)
			megabytes := 140 + 22*float64(svc) + 70*filling + 12*s.rng.Float64()
			read(from, memoryUsage, megabytes*1024*1024)
		}
	}

	for replica := range replicas {
		from := source{accounts, replica}
		used := min(poolSize, math.Round(poolSize*c.poolUsage*(0.85+0.3*s.rng.Float64())))
		read(from, connections, used, label{"db.client.connection.state", "used"})
		read(from, connections, poolSize-used, label{"db.client.connection.state", "idle"})
		read(from, maxConnections, poolSize)
	}

	read(source{service: notifications}, queueMessages, s.queue)
	for _, candidate := range incidents {
		value := 0.0
		if candidate == active {
			value = 1
		}
		read(source{service: simulator}, incidentActive, value, label{"scenario", candidate.Name})
	}
	return gauges
}

func deployLog(before, after string, now time.Time) *logRecord {
	return &logRecord{
		source:     source{service: fraudCheck},
		at:         now,
		severity:   severityInfo,
		text:       fmt.Sprintf("deploy: version %s is live (was %s)", after, before),
		attributes: []attribute{{"event", "deploy"}, {"version", after}},
	}
}

func catchUp(last, now time.Time) time.Time {
	if oldest := now.Add(-maxCatchUp); last.Before(oldest) {
		return oldest
	}
	return last
}

func poisson(mean float64, rng *rand.Rand) int {
	total := 0
	for remaining := mean; remaining > 0; remaining -= 10 {
		limit := math.Exp(-min(remaining, 10))
		for product := rng.Float64(); product > limit; product *= rng.Float64() {
			total++
		}
	}
	return total
}
