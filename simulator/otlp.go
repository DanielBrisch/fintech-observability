package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"
)

const (
	statusCodeError       = 2
	cumulativeTemporality = 2
)

type object = map[string]any

type exporter struct {
	client      *http.Client
	base        string
	lastWarning time.Time
}

func newExporter(base string) *exporter {
	return &exporter{client: &http.Client{Timeout: 5 * time.Second}, base: base}
}

func (e *exporter) spans(spans []*span, releases map[service]release) {
	groups := map[source][]object{}
	for _, s := range spans {
		groups[s.source] = append(groups[s.source], encodeSpan(s))
	}
	var resources []object
	for from, encoded := range groups {
		resources = append(resources, object{"resource": encodeResource(from, releases), "scopeSpans": []object{{"spans": encoded}}})
	}
	e.send("/v1/traces", "resourceSpans", resources)
}

func (e *exporter) logs(logs []*logRecord, releases map[service]release) {
	groups := map[source][]object{}
	for _, l := range logs {
		groups[l.source] = append(groups[l.source], encodeLog(l))
	}
	var resources []object
	for from, encoded := range groups {
		resources = append(resources, object{"resource": encodeResource(from, releases), "scopeLogs": []object{{"logRecords": encoded}}})
	}
	e.send("/v1/logs", "resourceLogs", resources)
}

func (e *exporter) metrics(t *totals, gauges []sample, releases map[service]release, now time.Time) {
	groups := map[source]map[*instrument][]object{}
	add := func(s series, point object) {
		if groups[s.source] == nil {
			groups[s.source] = map[*instrument][]object{}
		}
		point["attributes"] = encodeLabels(s.labels)
		point["timeUnixNano"] = nanoseconds(now)
		if s.instrument.kind != gaugeMetric {
			point["startTimeUnixNano"] = nanoseconds(releases[s.source.service].since)
		}
		groups[s.source][s.instrument] = append(groups[s.source][s.instrument], point)
	}
	for _, gauge := range gauges {
		add(gauge.series, object{"asDouble": gauge.value})
	}
	for s, value := range t.counters {
		add(s, object{"asDouble": value})
	}
	for s, h := range t.histograms {
		add(s, encodeHistogram(h))
		clear(h.exemplars[:])
	}

	var resources []object
	for from, instruments := range groups {
		var encoded []object
		for i, points := range instruments {
			encoded = append(encoded, encodeMetric(i, points))
		}
		resources = append(resources, object{"resource": encodeResource(from, releases), "scopeMetrics": []object{{"metrics": encoded}}})
	}
	e.send("/v1/metrics", "resourceMetrics", resources)
}

func (e *exporter) send(path, field string, resources []object) {
	if len(resources) == 0 {
		return
	}
	if err := e.post(path, object{field: resources}); err != nil && time.Since(e.lastWarning) > 10*time.Second {
		log.Printf("could not send telemetry: %v", err)
		e.lastWarning = time.Now()
	}
}

func (e *exporter) post(path string, body object) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	response, err := e.client.Post(e.base+path, "application/json", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	io.Copy(io.Discard, response.Body)
	if response.StatusCode >= http.StatusMultipleChoices {
		return errors.New(path + " answered " + response.Status)
	}
	return nil
}

func encodeResource(from source, releases map[service]release) object {
	return object{"attributes": encodeAttributes([]attribute{
		{"service.name", from.service.String()},
		{"service.namespace", "fintech"},
		{"service.version", releases[from.service].version},
		{"service.instance.id", from.String()},
		{"deployment.environment.name", "lab"},
	})}
}

func encodeSpan(s *span) object {
	encoded := object{
		"traceId":           s.context.trace.String(),
		"spanId":            s.context.span.String(),
		"name":              s.name,
		"kind":              s.kind,
		"startTimeUnixNano": nanoseconds(s.start),
		"endTimeUnixNano":   nanoseconds(s.end),
		"attributes":        encodeAttributes(s.attributes),
	}
	if s.parent != 0 {
		encoded["parentSpanId"] = s.parent.String()
	}
	if s.failure != "" {
		encoded["status"] = object{"code": statusCodeError, "message": s.failure}
	}
	return encoded
}

func encodeLog(l *logRecord) object {
	encoded := object{
		"timeUnixNano":   nanoseconds(l.at),
		"severityNumber": int(l.severity),
		"severityText":   l.severity.String(),
		"body":           object{"stringValue": l.text},
		"attributes":     encodeAttributes(l.attributes),
	}
	if l.context != (spanContext{}) {
		encoded["traceId"] = l.context.trace.String()
		encoded["spanId"] = l.context.span.String()
	}
	return encoded
}

func encodeMetric(i *instrument, points []object) object {
	data := object{"dataPoints": points}
	if i.kind != gaugeMetric {
		data["aggregationTemporality"] = cumulativeTemporality
	}
	if i.kind == counterMetric {
		data["isMonotonic"] = true
	}
	return object{"name": i.name, "unit": i.unit, "description": i.description, string(i.kind): data}
}

func encodeHistogram(h *histogram) object {
	var count uint64
	var buckets []string
	exemplars := []object{}
	for i, n := range h.counts {
		count += n
		buckets = append(buckets, strconv.FormatUint(n, 10))
		if e := h.exemplars[i]; e != nil {
			exemplars = append(exemplars, object{
				"timeUnixNano": nanoseconds(e.at),
				"asDouble":     e.seconds,
				"traceId":      e.context.trace.String(),
				"spanId":       e.context.span.String(),
			})
		}
	}
	return object{
		"count":          strconv.FormatUint(count, 10),
		"sum":            h.sum,
		"bucketCounts":   buckets,
		"explicitBounds": bounds,
		"exemplars":      exemplars,
	}
}

func encodeLabels(l labels) []object {
	attributes := []attribute{}
	for _, tag := range l {
		if tag.key != "" {
			attributes = append(attributes, attribute{tag.key, tag.value})
		}
	}
	return encodeAttributes(attributes)
}

func encodeAttributes(attributes []attribute) []object {
	encoded := make([]object, 0, len(attributes))
	for _, a := range attributes {
		var value object
		switch v := a.value.(type) {
		case int:
			value = object{"intValue": strconv.Itoa(v)}
		case float64:
			value = object{"doubleValue": v}
		default:
			value = object{"stringValue": v}
		}
		encoded = append(encoded, object{"key": a.key, "value": value})
	}
	return encoded
}

func nanoseconds(t time.Time) string {
	return strconv.FormatInt(t.UnixNano(), 10)
}
