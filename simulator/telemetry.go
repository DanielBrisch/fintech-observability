package main

import (
	"fmt"
	"maps"
	"sort"
	"time"
)

type service int

const (
	apiGateway service = iota
	auth
	payments
	fraudCheck
	accounts
	pix
	cards
	bankSlips
	fx
	notifications
	simulator
)

var serviceNames = [...]string{
	apiGateway:    "api-gateway",
	auth:          "auth",
	payments:      "payments",
	fraudCheck:    "fraud-check",
	accounts:      "accounts",
	pix:           "pix",
	cards:         "cards",
	bankSlips:     "bank-slips",
	fx:            "fx",
	notifications: "notifications",
	simulator:     "simulator",
}

func (s service) String() string {
	return serviceNames[s]
}

const replicas = 2

type source struct {
	service service
	replica int
}

func (s source) String() string {
	return fmt.Sprintf("%s-%d", s.service, s.replica)
}

type traceID struct {
	high, low uint64
}

func (t traceID) String() string {
	return fmt.Sprintf("%016x%016x", t.high, t.low)
}

type spanID uint64

func (s spanID) String() string {
	return fmt.Sprintf("%016x", uint64(s))
}

type spanContext struct {
	trace traceID
	span  spanID
}

type attribute struct {
	key   string
	value any
}

type spanKind int

const (
	kindInternal spanKind = iota + 1
	kindServer
	kindClient
	kindProducer
	kindConsumer
)

type span struct {
	source     source
	context    spanContext
	parent     spanID
	name       string
	kind       spanKind
	start      time.Time
	end        time.Time
	attributes []attribute
	failure    string
}

type severity int

const (
	severityInfo  severity = 9
	severityWarn  severity = 13
	severityError severity = 17
)

func (s severity) String() string {
	switch s {
	case severityError:
		return "ERROR"
	case severityWarn:
		return "WARN"
	default:
		return "INFO"
	}
}

type logRecord struct {
	source     source
	context    spanContext
	at         time.Time
	severity   severity
	text       string
	attributes []attribute
}

type metricKind string

const (
	gaugeMetric     metricKind = "gauge"
	counterMetric   metricKind = "sum"
	histogramMetric metricKind = "histogram"
)

type instrument struct {
	kind        metricKind
	name        string
	unit        string
	description string
}

var (
	transactions   = &instrument{counterMetric, "payments.transactions", "{transaction}", "Finished payments, by method, status and reason"}
	volume         = &instrument{counterMetric, "payments.volume", "BRL", "Total amount of the payments, by method, status and reason"}
	revenue        = &instrument{counterMetric, "payments.revenue", "BRL", "Fees earned on approved payments, by method"}
	httpDuration   = &instrument{histogramMetric, "http.server.request.duration", "s", "Duration of the requests served"}
	queueMessages  = &instrument{gaugeMetric, "notifications.queue.messages", "{message}", "Notifications waiting to be sent"}
	cpuUtilization = &instrument{gaugeMetric, "process.cpu.utilization", "1", "Fraction of the CPU in use"}
	memoryUsage    = &instrument{gaugeMetric, "process.memory.usage", "By", "Memory in use"}
	connections    = &instrument{gaugeMetric, "db.client.connection.count", "{connection}", "Connections in the pool, by state"}
	maxConnections = &instrument{gaugeMetric, "db.client.connection.max", "{connection}", "Maximum size of the pool"}
	incidentActive = &instrument{gaugeMetric, "simulator.incident.active", "", "1 while the simulated incident is active"}
)

type label struct {
	key, value string
}

type labels [3]label

type series struct {
	source     source
	instrument *instrument
	labels     labels
}

type sample struct {
	series series
	value  float64
}

type observation struct {
	series  series
	at      time.Time
	seconds float64
	context spanContext
}

type event struct {
	at   time.Time
	item any
}

var bounds = [...]float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

type histogram struct {
	counts    [len(bounds) + 1]uint64
	sum       float64
	exemplars [len(bounds) + 1]*observation
}

type totals struct {
	counters   map[series]float64
	histograms map[series]*histogram
}

func newTotals() totals {
	return totals{counters: map[series]float64{}, histograms: map[series]*histogram{}}
}

func (t *totals) add(s sample) {
	t.counters[s.series] += s.value
}

func (t *totals) observe(o observation) {
	h := t.histograms[o.series]
	if h == nil {
		h = &histogram{}
		t.histograms[o.series] = h
	}
	bucket := sort.SearchFloat64s(bounds[:], o.seconds)
	h.counts[bucket]++
	h.sum += o.seconds
	h.exemplars[bucket] = &o
}

func (t *totals) forget(svc service) {
	maps.DeleteFunc(t.counters, func(s series, _ float64) bool { return s.source.service == svc })
	maps.DeleteFunc(t.histograms, func(s series, _ *histogram) bool { return s.source.service == svc })
}
