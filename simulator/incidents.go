package main

import (
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

const (
	incidentDuration = 4 * time.Minute
	rampDuration     = 20 * time.Second

	stableFraudVersion = "2.3.1"
	faultyFraudVersion = "2.4.0"
)

type conditions struct {
	traffic             float64
	spiSlowness         float64
	fraudThreshold      float64
	fraudVersion        string
	cardNetworkFailures float64
	connectionWait      float64
	statementQuery      float64
	poolUsage           float64
	queueDelay          float64
}

func normalConditions() conditions {
	return conditions{
		traffic:             1,
		spiSlowness:         1,
		fraudThreshold:      0.9,
		fraudVersion:        stableFraudVersion,
		cardNetworkFailures: 0.004,
		connectionWait:      0.4,
		statementQuery:      22,
		poolUsage:           0.2,
		queueDelay:          0.05,
	}
}

type incident struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	apply       func(c *conditions, strength float64)
}

var incidents = []*incident{
	{
		Name:        "slow-spi",
		Description: "SPI, the central bank's instant payment system, slows down and Pix payments time out.",
		apply:       func(c *conditions, strength float64) { c.spiSlowness = 1 + 15*strength },
	},
	{
		Name:        "fraud-threshold-too-low",
		Description: "A deploy sets the fraud threshold to 0.09 instead of 0.90. There are no technical errors, but legitimate payments are declined.",
		apply: func(c *conditions, _ float64) {
			c.fraudThreshold = 0.09
			c.fraudVersion = faultyFraudVersion
		},
	},
	{
		Name:        "pool-exhausted",
		Description: "The statement query loses its index, exhausts the Postgres connection pool and makes payments fail.",
		apply: func(c *conditions, strength float64) {
			c.statementQuery = 22 + 1900*strength
			c.connectionWait = 0.4 + 1300*strength
			c.poolUsage = 0.2 + 0.8*strength
		},
	},
	{
		Name:        "card-network-down",
		Description: "The card network answers most attempts with a 503.",
		apply:       func(c *conditions, strength float64) { c.cardNetworkFailures = 0.004 + 0.85*strength },
	},
	{
		Name:        "black-friday",
		Description: "Traffic quadruples and the notification consumer falls behind.",
		apply:       func(c *conditions, strength float64) { c.traffic = 1 + 3*strength },
	},
}

func findIncident(name string) *incident {
	for _, candidate := range incidents {
		if candidate.Name == name {
			return candidate
		}
	}
	return nil
}

type injector struct {
	mu        sync.Mutex
	automatic bool
	active    *incident
	previous  *incident
	start     time.Time
	end       time.Time
	next      time.Time
}

func newInjector(automatic bool, now time.Time) *injector {
	return &injector{automatic: automatic, next: now.Add(3 * time.Minute)}
}

func (i *injector) trigger(chosen *incident, now time.Time) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.begin(chosen, now)
}

func (i *injector) begin(chosen *incident, now time.Time) {
	i.active, i.previous = chosen, chosen
	i.start, i.end = now, now.Add(incidentDuration)
}

func (i *injector) stop(now time.Time) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if ramped := now.Add(rampDuration); ramped.Before(i.end) {
		i.end = ramped
	}
}

func (i *injector) toggleAutomatic() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.automatic = !i.automatic
}

func (i *injector) advance(now time.Time, rng *rand.Rand) (conditions, *incident) {
	i.mu.Lock()
	defer i.mu.Unlock()

	if i.active != nil && !now.Before(i.end) {
		i.active = nil
		i.next = now.Add(time.Duration(150+rng.IntN(150)) * time.Second)
	}
	if i.active == nil && i.automatic && !now.Before(i.next) {
		options := slices.DeleteFunc(slices.Clone(incidents), func(o *incident) bool { return o == i.previous })
		i.begin(options[rng.IntN(len(options))], now)
	}

	c := normalConditions()
	if i.active != nil {
		rising := now.Sub(i.start).Seconds() / rampDuration.Seconds()
		falling := i.end.Sub(now).Seconds() / rampDuration.Seconds()
		i.active.apply(&c, max(0, min(1, rising, falling)))
	}
	return c, i.active
}

func (i *injector) state() object {
	i.mu.Lock()
	defer i.mu.Unlock()
	var active any
	if i.active != nil {
		active = i.active.Name
	}
	return object{"active": active, "automatic": i.automatic, "incidents": incidents}
}
