package main

import (
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	approved = "approved"
	declined = "declined"
	failed   = "failed"
)

type outcome struct {
	status string
	reason string
}

var success = outcome{status: approved}

func decline(reason string) outcome {
	return outcome{declined, reason}
}

func fail(reason string) outcome {
	return outcome{failed, reason}
}

func (o outcome) httpStatus() int {
	switch o.status {
	case approved:
		return http.StatusOK
	case declined:
		return http.StatusUnprocessableEntity
	}
	switch o.reason {
	case "spi_timeout":
		return http.StatusGatewayTimeout
	case "card_network_unavailable":
		return http.StatusBadGateway
	case "no_db_connection":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func (o outcome) failure() string {
	if o.status == failed {
		return o.reason
	}
	return ""
}

type point struct {
	source source
	span   spanID
}

type handler func(at point) outcome

type scene struct {
	clock      time.Time
	conditions conditions
	trace      traceID
	replica    int
	rng        *rand.Rand
	events     []event
}

func newScene(start time.Time, c conditions, rng *rand.Rand) *scene {
	trace := traceID{rng.Uint64(), 1 + rng.Uint64N(math.MaxUint64)}
	return &scene{clock: start, conditions: c, trace: trace, replica: rng.IntN(replicas), rng: rng}
}

func (s *scene) chance(probability float64) bool {
	return s.rng.Float64() < probability
}

func (s *scene) lognormal(median, spread float64) float64 {
	return median * math.Exp(spread*s.rng.NormFloat64())
}

func (s *scene) wait(milliseconds float64) {
	s.clock = s.clock.Add(time.Duration(milliseconds * float64(time.Millisecond)))
}

func (s *scene) work(median float64) {
	s.wait(s.lognormal(median, 0.35))
}

func (s *scene) emit(item any) {
	s.events = append(s.events, event{s.clock, item})
}

func (s *scene) begin(from source, parent spanID, name string, kind spanKind, attributes ...attribute) *span {
	return &span{
		source:     from,
		context:    spanContext{s.trace, spanID(1 + s.rng.Uint64N(math.MaxUint64))},
		parent:     parent,
		name:       name,
		kind:       kind,
		start:      s.clock,
		attributes: attributes,
	}
}

func (s *scene) end(current *span, failure string) {
	current.end = s.clock
	current.failure = failure
	s.emit(current)
}

func (s *scene) instance(of service) source {
	return source{of, (s.replica + int(of)) % replicas}
}

func (s *scene) entry(method, route string, serve handler) outcome {
	return s.handle(s.instance(apiGateway), 0, method, route, serve)
}

func (s *scene) call(from point, to service, method, route string, serve handler) outcome {
	client := s.begin(from.source, from.span, method+" "+to.String(), kindClient,
		attribute{"http.request.method", method}, attribute{"server.address", to.String()})
	s.work(0.5)
	result := s.handle(s.instance(to), client.context.span, method, route, serve)
	s.work(0.5)
	client.attributes = append(client.attributes, attribute{"http.response.status_code", result.httpStatus()})
	s.end(client, result.failure())
	return result
}

func (s *scene) handle(at source, parent spanID, method, route string, serve handler) outcome {
	server := s.begin(at, parent, method+" "+route, kindServer,
		attribute{"http.request.method", method}, attribute{"http.route", route})
	s.work(1.2)
	result := serve(point{at, server.context.span})
	status := result.httpStatus()
	server.attributes = append(server.attributes, attribute{"http.response.status_code", status})
	s.end(server, result.failure())

	s.emit(observation{
		series: series{at, httpDuration, labels{
			{"http.request.method", method},
			{"http.route", route},
			{"http.response.status_code", strconv.Itoa(status)},
		}},
		at:      s.clock,
		seconds: s.clock.Sub(server.start).Seconds(),
		context: server.context,
	})
	return result
}

func (s *scene) dependency(from point, peer, name string, milliseconds float64, failure string, attributes ...attribute) {
	client := s.begin(from.source, from.span, name, kindClient, append(attributes, attribute{"peer.service", peer})...)
	s.wait(milliseconds)
	s.end(client, failure)
}

func (s *scene) partner(from point, peer, name string, milliseconds float64, failure string) {
	method, _, _ := strings.Cut(name, " ")
	s.dependency(from, peer, name, milliseconds, failure,
		attribute{"http.request.method", method}, attribute{"server.address", peer})
}

func (s *scene) postgres(from point, query, table string, milliseconds float64) {
	operation, _, _ := strings.Cut(query, " ")
	s.dependency(from, "postgres", operation+" "+table, milliseconds, "",
		attribute{"db.system.name", "postgresql"},
		attribute{"db.operation.name", operation},
		attribute{"db.collection.name", table},
		attribute{"db.query.text", query})
}

func (s *scene) redis(from point, operation string) {
	s.dependency(from, "redis", operation, s.lognormal(0.6, 0.4), "",
		attribute{"db.system.name", "redis"}, attribute{"db.operation.name", operation})
}

func (s *scene) log(at point, level severity, text string, attributes ...attribute) {
	s.emit(&logRecord{
		source:     at.source,
		context:    spanContext{s.trace, at.span},
		at:         s.clock,
		severity:   level,
		text:       text,
		attributes: attributes,
	})
}

func (s *scene) count(at point, what *instrument, value float64, tags labels) {
	s.emit(sample{series{at.source, what, tags}, value})
}

func (s *scene) publish(from point, queue string, to service, consume func(at point)) {
	attributes := func(operation string) []attribute {
		return []attribute{
			{"messaging.system", "rabbitmq"},
			{"messaging.destination.name", queue},
			{"messaging.operation.type", operation},
		}
	}
	send := s.begin(from.source, from.span, "send "+queue, kindProducer, attributes("send")...)
	s.work(1.5)
	s.end(send, "")

	published := s.clock
	s.wait(s.lognormal(s.conditions.queueDelay*1000, 0.15))
	consumer := s.instance(to)
	process := s.begin(consumer, send.context.span, "process "+queue, kindConsumer, attributes("process")...)
	s.work(2)
	consume(point{consumer, process.context.span})
	s.end(process, "")
	s.clock = published
}
