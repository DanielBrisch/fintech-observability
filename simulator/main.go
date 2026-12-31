package main

import (
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	target := envOr("ALLOY_OTLP_URL", "http://alloy:4318")
	address := envOr("LISTEN_ADDRESS", "0.0.0.0") + ":8090"
	faults := newInjector(os.Getenv("INCIDENTS") != "manual", wallClock())

	go func() { log.Fatal(http.ListenAndServe(address, controlHandler(faults))) }()
	log.Printf("sending telemetry to %s, incident simulator at http://%s", target, address)

	sim := newSimulation(faults, newExporter(target), wallClock())
	for {
		time.Sleep(tick)
		sim.step(wallClock())
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func wallClock() time.Time {
	return time.Now().Round(0)
}
