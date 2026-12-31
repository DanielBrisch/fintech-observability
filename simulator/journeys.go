package main

import (
	"fmt"
	"math"
	"strconv"
)

const (
	connectionTimeout = 2000.0
	spiTimeout        = 3000.0
)

type paymentMethod struct {
	name      string
	route     string
	median    float64
	spread    float64
	feeRate   float64
	flatFee   float64
	provider  service
	operation string
	transfer  func(s *scene, at point) outcome
}

var (
	pixPayment = paymentMethod{
		name: "pix", route: "/v1/pix", median: 85, spread: 1.1, feeRate: 0.0099,
		provider: pix, operation: "/orders", transfer: (*scene).sendPix,
	}
	cardPayment = paymentMethod{
		name: "card", route: "/v1/cards/purchases", median: 120, spread: 0.9, feeRate: 0.0299,
		provider: cards, operation: "/authorize", transfer: (*scene).authorizeCard,
	}
	bankSlipPayment = paymentMethod{
		name: "bank_slip", route: "/v1/bank-slips/pay", median: 310, spread: 0.8, flatFee: 2.5,
		provider: bankSlips, operation: "/settle", transfer: (*scene).settleBankSlip,
	}
	fxPayment = paymentMethod{
		name: "fx", route: "/v1/fx/orders", median: 900, spread: 0.8, feeRate: 0.015,
		provider: fx, operation: "/execute", transfer: (*scene).executeFX,
	}
)

func (s *scene) play() bool {
	switch roll := s.rng.Float64(); {
	case roll < 0.45:
		s.checkAccount()
		return false
	case roll < 0.82:
		s.pay(pixPayment)
	case roll < 0.94:
		s.pay(cardPayment)
	case roll < 0.985:
		s.pay(bankSlipPayment)
	default:
		s.pay(fxPayment)
	}
	return true
}

func (s *scene) checkAccount() {
	route, internalRoute, read := "/v1/balance", "/balance", s.readBalance
	if s.chance(0.35) {
		route, internalRoute, read = "/v1/statement", "/statement", s.readStatement
	}
	s.entry("GET", route, func(at point) outcome {
		s.validateSession(at)
		return s.call(at, accounts, "GET", internalRoute, read)
	})
}

func (s *scene) readBalance(at point) outcome {
	s.redis(at, "GET")
	if s.chance(0.8) {
		return success
	}
	if connection := s.acquireConnection(at); connection != success {
		return connection
	}
	s.postgres(at, "SELECT balance FROM accounts WHERE id = $1", "accounts", s.lognormal(4, 0.4))
	return success
}

func (s *scene) readStatement(at point) outcome {
	if connection := s.acquireConnection(at); connection != success {
		return connection
	}
	duration := s.lognormal(s.conditions.statementQuery, 0.3)
	s.postgres(at, "SELECT * FROM ledger_entries WHERE account_id = $1 AND created_at > $2", "ledger_entries", duration)
	if duration > 500 {
		s.log(at, severityWarn, fmt.Sprintf("slow query on ledger_entries: %.0f ms, full scan (no index on created_at)", duration),
			attribute{"db.collection.name", "ledger_entries"}, attribute{"duration_ms", int(duration)})
	}
	return success
}

func (s *scene) pay(method paymentMethod) {
	amount := math.Round(100*max(1, min(50_000, s.lognormal(method.median, method.spread)))) / 100
	received := s.clock
	s.entry("POST", method.route, func(at point) outcome {
		s.validateSession(at)
		result := s.call(at, payments, "POST", "/payments", func(at point) outcome {
			result := s.process(at, method, amount)
			s.recordResult(at, method, amount, result)
			s.publish(at, "payments.events", notifications, s.notify)
			return result
		})

		status, duration, level := result.httpStatus(), int(s.clock.Sub(received).Milliseconds()), severityInfo
		if result.status == failed {
			level = severityError
		}
		s.log(at, level, fmt.Sprintf("POST %s %d %d ms", method.route, status, duration),
			attribute{"http.route", method.route}, attribute{"http.response.status_code", status}, attribute{"duration_ms", duration})
		return result
	})
}

func (s *scene) validateSession(from point) {
	s.call(from, auth, "POST", "/sessions/validate", func(at point) outcome {
		s.redis(at, "GET")
		s.work(2)
		if s.chance(0.3) {
			s.leakCPF(at)
		}
		return success
	})
}

func (s *scene) leakCPF(at point) {
	cpf := s.invalidCPF()
	s.log(at, severityInfo, "session renewed for CPF "+cpf, attribute{"customer.cpf", cpf})
}

func (s *scene) process(from point, method paymentMethod, amount float64) outcome {
	assessment := s.call(from, fraudCheck, "POST", "/assess", func(at point) outcome {
		return s.assessFraud(at, method, amount)
	})
	if assessment != success {
		return assessment
	}
	if hold := s.call(from, accounts, "POST", "/hold", s.holdFunds); hold != success {
		return hold
	}

	transfer := s.call(from, method.provider, "POST", method.operation, func(at point) outcome {
		return method.transfer(s, at)
	})
	if transfer != success {
		s.call(from, accounts, "POST", "/release", s.bookEntry)
		return transfer
	}
	booking := s.call(from, accounts, "POST", "/capture", s.bookEntry)
	if s.chance(0.0008) {
		return fail("internal_error")
	}
	return booking
}

func (s *scene) assessFraud(at point, method paymentMethod, amount float64) outcome {
	s.redis(at, "HGETALL")
	score := math.Pow(s.rng.Float64(), 7)
	model := s.begin(at.source, at.span, "model.score", kindInternal, attribute{"fraud.score", score})
	s.work(18)
	s.end(model, "")

	threshold := s.conditions.fraudThreshold
	if score <= threshold {
		return success
	}
	s.log(at, severityWarn,
		fmt.Sprintf("%s of %s blocked: score %.2f is above the %.2f threshold", method.name, formatBRL(amount), score, threshold),
		attribute{"fraud.score", score}, attribute{"fraud.threshold", threshold},
		attribute{"method", method.name}, attribute{"amount", amount})
	return decline("suspected_fraud")
}

func (s *scene) holdFunds(at point) outcome {
	if connection := s.acquireConnection(at); connection != success {
		return connection
	}
	s.postgres(at, "UPDATE accounts SET held = held + $1 WHERE id = $2 AND balance >= $1", "accounts", s.lognormal(6, 0.4))
	switch roll := s.rng.Float64(); {
	case roll < 0.045:
		return decline("insufficient_funds")
	case roll < 0.06:
		return decline("limit_exceeded")
	default:
		return success
	}
}

func (s *scene) bookEntry(at point) outcome {
	if connection := s.acquireConnection(at); connection != success {
		return connection
	}
	s.postgres(at, "INSERT INTO ledger_entries (account_id, amount, kind) VALUES ($1, $2, $3)", "ledger_entries", s.lognormal(8, 0.4))
	return success
}

func (s *scene) sendPix(at point) outcome {
	s.partner(at, "dict", "GET /keys/{key}", s.lognormal(35, 0.4), "")
	if s.chance(0.02) {
		return decline("invalid_key")
	}
	for attempt := 1; attempt <= 2; attempt++ {
		duration := s.lognormal(190*s.conditions.spiSlowness, 0.4)
		if duration < spiTimeout {
			s.partner(at, "spi", "POST /orders", duration, "")
			return success
		}
		s.partner(at, "spi", "POST /orders", spiTimeout, "timeout")
		s.log(at, severityError, fmt.Sprintf("SPI did not answer within %.0f ms (attempt %d of 2)", spiTimeout, attempt),
			attribute{"peer.service", "spi"}, attribute{"attempt", attempt})
	}
	return fail("spi_timeout")
}

func (s *scene) authorizeCard(at point) outcome {
	for attempt := 1; attempt <= 2; attempt++ {
		duration := s.lognormal(220, 0.35)
		if !s.chance(s.conditions.cardNetworkFailures) {
			s.partner(at, "card-network", "POST /authorizations", duration, "")
			if s.chance(0.07) {
				return decline("issuer_declined")
			}
			return success
		}
		s.partner(at, "card-network", "POST /authorizations", duration, "503")
		s.log(at, severityError, fmt.Sprintf("card network answered 503 (attempt %d of 2)", attempt),
			attribute{"peer.service", "card-network"}, attribute{"attempt", attempt})
	}
	return fail("card_network_unavailable")
}

func (s *scene) settleBankSlip(at point) outcome {
	s.partner(at, "slip-registry", "POST /bank-slips/settle", s.lognormal(140, 0.4), "")
	if s.chance(0.02) {
		return decline("slip_expired")
	}
	return success
}

func (s *scene) executeFX(at point) outcome {
	s.partner(at, "fx-desk", "GET /quotes/usd-brl", s.lognormal(60, 0.4), "")
	s.partner(at, "fx-desk", "POST /orders", s.lognormal(180, 0.4), "")
	return success
}

func (s *scene) acquireConnection(at point) outcome {
	duration := s.lognormal(s.conditions.connectionWait, 0.6)
	acquire := s.begin(at.source, at.span, "pool.acquire_connection", kindInternal)
	if duration < connectionTimeout {
		s.wait(duration)
		s.end(acquire, "")
		return success
	}
	s.wait(connectionTimeout)
	s.end(acquire, "pool exhausted")
	s.log(at, severityError, fmt.Sprintf("no free Postgres connection after %.0f ms", connectionTimeout))
	return fail("no_db_connection")
}

func (s *scene) recordResult(at point, method paymentMethod, amount float64, result outcome) {
	tags := labels{{"method", method.name}, {"status", result.status}}
	attributes := []attribute{{"method", method.name}, {"status", result.status}, {"amount", amount}}
	text := fmt.Sprintf("%s of %s %s", method.name, formatBRL(amount), result.status)
	if result.reason != "" {
		tags[2] = label{"reason", result.reason}
		attributes = append(attributes, attribute{"reason", result.reason})
		text += ": " + result.reason
	}

	s.count(at, transactions, 1, tags)
	s.count(at, volume, amount, tags)
	if result == success {
		s.count(at, revenue, amount*method.feeRate+method.flatFee, labels{{"method", method.name}})
	}

	record := s.begin(at.source, at.span, "record result", kindInternal, attributes...)
	s.work(0.3)
	s.end(record, "")

	level := severityInfo
	if result.status == failed {
		level = severityError
	}
	s.log(at, level, text, attributes...)
}

func (s *scene) notify(at point) {
	s.dependency(at, "push", "POST /push", s.lognormal(70, 0.5), "", attribute{"http.request.method", "POST"})
	if delay := s.conditions.queueDelay; delay > 10 {
		s.log(at, severityWarn, fmt.Sprintf("queue is behind: notification sent %.0f s after the payment", delay), attribute{"delay_s", delay})
	}
}

func (s *scene) invalidCPF() string {
	digits := make([]int, 9, 11)
	for i := range digits {
		digits[i] = s.rng.IntN(10)
	}
	digits = append(digits, cpfCheckDigit(digits))
	digits = append(digits, (cpfCheckDigit(digits)+1)%10)

	text := make([]byte, len(digits))
	for i, digit := range digits {
		text[i] = byte('0' + digit)
	}
	return fmt.Sprintf("%s.%s.%s-%s", text[:3], text[3:6], text[6:9], text[9:])
}

func cpfCheckDigit(digits []int) int {
	sum := 0
	for i, digit := range digits {
		sum += digit * (len(digits) + 1 - i)
	}
	return sum * 10 % 11 % 10
}

func formatBRL(amount float64) string {
	cents := int64(math.Round(amount * 100))
	whole := strconv.FormatInt(cents/100, 10)
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return fmt.Sprintf("R$%s.%02d", whole, cents%100)
}
