# Fintech Observability

An end-to-end observability stack for a simulated payments platform. Ten services process Pix, card, bank slip and foreign exchange payments and export metrics, logs and traces through OpenTelemetry to Grafana Alloy, Mimir, Loki and Tempo. Reproducible incidents can be triggered on demand and investigated in Grafana, from the business impact down to a single request.

## Dashboards

**Business overview**: payment volume, approval rate and losses, with the reason behind each one.

![Business overview over fifteen minutes: R$802K approved, a 79.3% approval rate and R$39K lost to failures. Technical failures rise at 12:21, and suspected fraud rises after a deploy at 12:28](docs/business-overview.jpg)

**Engineering overview**: requests per second, errors, p50, p95 and p99, broken down by route, service and dependency.

![Engineering overview over the same fifteen minutes: the p99 rises from half a second to 7 seconds between 12:21 and 12:25, along with 504 errors. After the deploy at 12:28, errors stay at 0% and the p99 at 497 ms](docs/engineering-overview.jpg)

Both screenshots cover the same fifteen minutes, with two incidents:

- **At 12:21, SPI slows down.** Both dashboards show it: the p99 goes from half a second to more than 7 seconds, Pix payments fail with a 504, and R$39K is lost to failures.
- **At 12:28, a deploy lowers the fraud threshold.** Only the business dashboard shows it: errors stay at 0% and latency is normal, but the fraud check rejects legitimate payments and the approval rate drops.

There are three more dashboards: **Service health** (one service in depth, with its map, logs and traces), **SLO and alerts** (error budget and alert history) and **Stack health** (the observability stack itself).

## Architecture

![Architecture diagram: the simulated payments platform sends metrics, traces and logs through OpenTelemetry to Alloy, which masks CPFs and forwards them to Mimir, Tempo and Loki. Grafana queries the three backends](docs/architecture.png)

| Component | Role |
|---|---|
| **Simulator** (Go) | Generates the traffic, the telemetry and the incidents of the payments platform. It is the only custom code in the project |
| **OpenTelemetry** | Format of everything that the simulator exports: OTLP, with the standard attribute names |
| **Alloy** | Single entry point. Masks CPFs, batches the data and sends it to each backend. Also scrapes the metrics of the stack itself |
| **Mimir** | Stores the metrics, answers PromQL, evaluates the rules and runs the Alertmanager |
| **Loki** | Stores the logs and answers LogQL |
| **Tempo** | Stores the traces, answers TraceQL and derives the service map from them |
| **Grafana** | Queries the three backends and links metrics, logs and traces to one another |

Prometheus is not a separate component. Alloy does the scraping, and Mimir takes care of storage and rules, both with the Prometheus metric format and query language.

The diagram is editable: open [docs/architecture.drawio](docs/architecture.drawio) in [draw.io](https://app.diagrams.net). Icons: the official logo of each project, [Devicon](https://devicon.dev), [Tabler Icons](https://tabler.io/icons), [Simple Icons](https://simpleicons.org) and the AWS library included in draw.io.

<details>
<summary>Brazilian payment terms</summary>

| Term | Meaning |
|---|---|
| Pix | Brazil's instant payment system, operated by the central bank |
| SPI | Central bank system that settles each Pix payment |
| DICT | Directory that resolves a Pix key, such as a phone number or an e-mail address, to an account |
| CPF | Brazilian taxpayer ID, the personal data that this project masks |
| Bank slip | *Boleto*, a bill with a barcode that can be paid at any bank |

</details>

## Getting started

Requirements:

- **WSL 2** with `curl`, `unzip` and `tar`
- **[Go](https://go.dev/dl) 1.22 or later**, on Windows or inside WSL
- **1.5 GB of free memory in WSL**

In PowerShell:

```powershell
git clone https://github.com/DanielBrisch/fintech-observability.git
cd fintech-observability
wsl bash ./stack.sh up
```

Neither Docker nor root access is required. The first run downloads about 840 MB of official binaries, with pinned versions and checksums, and Grafana installs three exploration plugins, also pinned. After that, the stack starts in about a minute.

| Address | Description |
|---|---|
| <http://localhost:3000> | Grafana, starting on the business overview |
| <http://localhost:8090> | Incident simulator |
| <http://localhost:12345/graph> | Telemetry pipeline inside Alloy |

| Command | Description |
|---|---|
| `wsl bash ./stack.sh status` | Shows what is running and how much memory it uses |
| `wsl bash ./stack.sh logs loki` | Follows the log of one component |
| `wsl bash ./stack.sh down` | Stops everything |
| `wsl bash ./stack.sh clean` | Deletes the stored metrics, logs and traces. Dashboards saved in Grafana are kept |

If WSL shuts down, the stack stops with it. Run `up` again to resume: the history is on disk, and at most the last few seconds are lost.

> [!WARNING]
> Grafana grants admin access without a password. This is only safe because every port is bound to `localhost`. Do not expose it to a network as it is.

## Investigating an incident

By default, the simulator triggers a random incident every few minutes, and each one lasts 4 minutes. Incidents can also be triggered by hand in the [incident simulator](http://localhost:8090).

**1. Measure the impact.** In **Business overview**, check whether the approved volume dropped and which reason grew in "Declined and failed volume by reason".

**2. Separate technical failures from business declines.** In **Engineering overview**, check the errors and the p99. If both are normal, look at the decline reasons and at recent deploys. Otherwise, the tables show which service or dependency is responsible.

**3. Isolate the service.** Select its name to open **Service health**. The map shows its callers and dependencies.

![Service health for pix during the SPI incident: 25.6% errors and a p95 of 7.18 s. The service map shows SPI as the source of the failures, and the latency jumps at 12:21](docs/service-health.jpg)

**4. Open a single request.** On the latency chart, select a diamond and then **Open the trace**. Find the longest or the failed span and open the logs of that request.

![Trace of a R$2,319.20 Pix payment that failed: two calls to SPI, both cut off at 3 seconds, account for almost all of its 6.12 seconds](docs/trace.jpg)

**5. Review the alerts.** **SLO and alerts** shows how fast the error budget is being consumed and when each alert fired. In this run, the five incidents were triggered one after another.

![SLO and alerts over twenty minutes: the fraud, SPI, card network, connection pool and Black Friday incidents each fired their own alerts, and 92.69% of the payments had no technical failure](docs/slo-and-alerts.jpg)

**6. Confirm the cause.** The **Simulated incidents** switch, at the top of every dashboard, marks on the charts when each incident was active.

| Incident | Effect | Alerts |
|---|---|---|
| `slow-spi` | SPI becomes 16 times slower and part of the Pix payments time out | `PixSlow`, `PaymentsFailing` |
| `fraud-threshold-too-low` | A deploy sets the fraud threshold to 0.09 instead of 0.90. There are no technical errors, but legitimate payments are declined | `ApprovalsDownWithoutErrors` |
| `pool-exhausted` | The statement query loses its index and exhausts the Postgres connection pool, which makes payments fail | `ConnectionPoolNearLimit`, `PaymentsFailing` |
| `card-network-down` | The card network answers most attempts with a 503 | `PaymentsFailing` |
| `black-friday` | Traffic quadruples and the notification consumer falls behind | `NotificationQueueGrowing` |

To disable the random incidents, restart the simulator in manual mode:

```powershell
wsl bash ./stack.sh down simulator
wsl env INCIDENTS=manual bash ./stack.sh up
```

## Example queries

The **Drilldown** menu in Grafana explores metrics, logs and traces without writing queries. To run the ones below, open **Explore** and select the data source.

Mimir (PromQL), approved volume by method in the last hour:

```promql
sum by (method) (increase(payments_volume_BRL_total{status="approved"}[1h]))
```

Mimir, p99 by route at the API gateway:

```promql
histogram_quantile(0.99, sum by (http_route, le) (
  rate(http_server_request_duration_seconds_bucket{service_name="api-gateway"}[5m])
))
```

Loki (LogQL), payments above R$500 blocked by the fraud check:

```logql
{service_name="fraud-check"} | severity_text="WARN" | amount > 500
```

Loki, declines by reason every 5 minutes:

```logql
sum by (reason) (count_over_time({service_name="payments"} | status="declined" [5m]))
```

Tempo (TraceQL), failed payments above R$1,000:

```traceql
{ span.amount > 1000.0 && span.status = "failed" }
```

Tempo, payments in which SPI took more than 1 second:

```traceql
{ resource.service.name = "payments" } >> { span.peer.service = "spi" && duration > 1s }
```

The amount requires the decimal part (`1000.0`). With `1000`, Tempo returns nothing, because the attribute is a decimal number.

## Design decisions

- **CPFs are never stored.** The simulator writes made-up, invalid CPFs to the logs on purpose, and Alloy masks them before they reach Loki. If the masking fails, the batch is dropped.
- **Dependencies are measured by their callers.** Postgres, Redis and the partners export no telemetry of their own. Tempo derives their request rate, errors and latency from the client spans.
- **Few labels in Loki.** Only `service_name` and `service_namespace` are indexed. `trace_id`, amount and method are stored as structured metadata, which can be filtered without multiplying the number of streams.
- **SLO alerts based on burn rate.** The target is 99.5% of payments without a technical failure. Business declines, such as insufficient funds or suspected fraud, do not count as failures. The windows are 1, 3 and 15 minutes because the incidents are short. In production, 5 minutes and 1 hour are common for the critical alert, and 30 minutes and 6 hours for the slower one.
- **Mimir as a single process.** Query sharding is disabled: with one node, it only fills the queue and makes dashboards fail with a 429.
- **Seven days of retention.** Running continuously, the stack writes a little over 1 GB a day, almost all of it traces.
- **Data on the Linux file system.** It is stored in `~/.local/share/fintech-observability` instead of `/mnt/c`, which is slower and handles memory-mapped files poorly.

## Customization

| To change | Edit |
|---|---|
| Dashboards | Edit them in Grafana, export the JSON and replace the file in `config/grafana/dashboards` |
| Alerts and SLO | `config/mimir/rules/anonymous/payments.yaml` |
| Alert destinations | `config/mimir/alertmanager.yaml` (webhooks, Discord, Telegram and others) |
| Telemetry pipeline | `config/alloy/config.alloy` |
| Grafana data sources (Postgres, Elasticsearch and others) | Remove them from `disable_plugins` in `config/grafana/grafana.ini` |
| Incidents | `simulator/incidents.go` |
| Behavior of each service | `simulator/journeys.go` |
| Architecture diagram | `docs/architecture.drawio`, exported to `docs/architecture.png` |

Dashboards and alerts are reloaded automatically within 15 seconds. For the other files, restart the component:

```powershell
wsl bash ./stack.sh down alloy
wsl bash ./stack.sh up
```

When the code of the simulator changes, `up` rebuilds and restarts it. To run its tests:

```powershell
go -C simulator test ./...
```

## Docker

`compose.yaml` runs the same stack with the same configuration files:

```powershell
docker compose up -d --build
```

This setup has **not been tested yet**. The versions and the configuration files are the ones used by `stack.sh`, but it may need adjustments on the first run.

## Uninstall

Everything outside the project folder is in a single directory inside WSL:

```powershell
wsl bash ./stack.sh down
wsl bash -c 'rm -rf ~/.local/share/fintech-observability'
```
