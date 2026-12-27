# Retention Radar

Finds drops in player retention for Roblox games, and shows which platform and which game
update they came with.

Game servers send events in batches. A Go service stores each batch safely, works out how many
new players come back after 1, 7 and 30 days, and compares every day with what the past four
weeks predict.

![Dashboard with a drop in day-1 retention for mobile players after version 418](docs/dashboard.png)

*The demo, with made-up data: an update hurts mobile players for a week.*

## Try it

You need [Go](https://go.dev/dl/) 1.24 or newer. There is nothing else to install.

    git clone https://github.com/ydaffe/retention-radar
    cd retention-radar
    go run ./cmd/radar demo

Then open http://127.0.0.1:8080.

## How it works

```mermaid
flowchart LR
  A[Roblox server<br>Luau] -- numbered batches --> B[HTTP API]
  B --> C[(Log on disk)]
  C --> D[State in memory]
  D <--> E[(Snapshot)]
  D --> F[Drop detector] --> G[Dashboard]
```

- **An accepted batch is not lost in a crash.** The service answers only after the batch has been
  flushed to disk. Batches that arrive together share one flush.
- **A retry is not counted twice.** Each game server numbers its batches, so the service only has to
  remember one number per server, not every event.
- **A restart picks up where it stopped.** A snapshot holds the results and the position in the log
  in one file, so the two always match.
- **An outage does not hurt the game.** The Luau client retries with growing waits, and limits how
  much it keeps in memory.
- **Player IDs are hashed** before anything is written, and a player can be deleted.

[docs/design.md](docs/design.md) explains the reasons, the alternatives and the limits.

## Results

**Crashes.** A test kills the server 15 times while 20 clients send and retry. Every batch must be
counted exactly once. Snapshots are written every 3 ms during the test, so that kills land in the
middle of them. This covers a killed process, not a power cut.

    go test ./cmd/radar -v

**Load.** 100 events per batch, 200 simulated game servers, 10 seconds per row. The service and the
load generator shared one 2-core cloud machine (Xeon, 2.1 GHz). Latency counts from when a batch
was due.

| Events per second | p50 | p99 |
|---|---|---|
| 20,000 | 1.8 ms | 3.6 ms |
| 50,000 | 1.6 ms | 3.8 ms |
| 100,000 | 1.4 ms | 5.0 ms |
| 200,000 | 2.7 ms | 17.4 ms |

At the end it held about 975,000 players and had used at most 175 MB of memory.

**Drop detection.** Measured on simulated games with 30% day-1 retention, not on a real game. The
table compares it with a common rule of thumb. "Caught" means within 3 days.

| Rule | New players a day | False alarms per 100 days | 10% drop caught | 20% drop caught | 30% drop caught |
|---|---|---|---|---|---|
| This detector | 300 | 0.30 | 11% | 70% | 99% |
| | 1,000 | 0.57 | 52% | 99% | 100% |
| | 5,000 | 0.90 | 88% | 100% | 100% |
| 20% below the 7-day average | 300 | 2.27 | 40% | 87% | 100% |
| | 1,000 | 0.10 | 16% | 84% | 100% |
| | 5,000 | 0.00 | 3% | 85% | 100% |

The rule of thumb is fine for large drops. The detector is better at small drops in games with
1,000 or more new players a day, at the price of a few more false alarms. In small games it raises
far fewer false alarms, but also misses more. Run it yourself with `go run ./cmd/radar eval`.

## Use it with a game

1. Set three different random texts of at least 16 characters, and start the service. In PowerShell,
   use `$env:INGEST_KEY = "..."` instead of `export`.

       export INGEST_KEY=...   # game servers send with this
       export READ_KEY=...     # opens the dashboard
       export PLAYER_KEY=...   # hashes player IDs; never change it
       go run ./cmd/radar serve

2. Put it behind a web server that adds HTTPS. The service itself speaks plain HTTP and listens
   only on your own machine unless you set `-addr`.
3. Add the files in [`roblox/`](roblox) to your game. The steps are at the top of
   [`Radar.server.luau`](roblox/Radar.server.luau).

The Luau client is tested outside Roblox, and its output is checked against the real API. The setup
script that connects it to Roblox has not been run in a live game yet.

| Request | Key | Does |
|---|---|---|
| `POST /v1/batches` | ingest | Adds up to 500 events |
| `DELETE /v1/players/{id}` | ingest | Forgets a player |
| `GET /v1/report` | read | Retention and drops |
| `GET /v1/stats` | read | Counts, duplicates and missing batches |
| `GET /healthz` | none | 200 while the service can store data |

## Development

    go test ./...
    luau roblox/tests/client_test.luau    # needs luau from github.com/luau-lang/luau

Built by [Younoussa Daffe](https://github.com/ydaffe) and [Claude](https://claude.ai). MIT licensed.
Not affiliated with Roblox.
