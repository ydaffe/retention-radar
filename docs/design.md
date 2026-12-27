# Design

The goal is to notice within a day or two that new players have stopped coming back, and to point
at the likely cause. Wrong numbers are worse than no numbers, so most of the design is about
counting every event once.

## Storing events

**A log instead of a database.** Events are added to a log file, and one goroutine reads the log and
updates the results in memory. Requests wait only for the log, so slow work such as a snapshot never
delays a game server. A database such as Postgres would also do the job, and would be the better
choice for ad-hoc queries or for more than one machine. It would add something to install and run,
and the questions asked here are few and fixed.

**Sharing flushes.** Flushing a file to disk (fsync) is slow, but costs about the same for one batch
as for a hundred. While one flush runs, new batches queue up and go out together in the next. The
queue is limited. When it is full, the service answers 503 and the client tries again later.

**After a failed flush, the log stops for good.** Linux may drop the unwritten data and still report
success the next time. Trying again could confirm data that is gone, so the service refuses new data
until it is restarted and has checked the file.

**Recovery.** Every record has a length and a checksum. An invalid end of the newest file is taken
to be an interrupted write that was never confirmed. It is cut off and kept in a `.torn` file.
Damage in an older file stops the service from starting, since confirmed data is missing.

One case cannot be told apart: if the disk itself damages confirmed records in the newest file,
they look like an interrupted write. The service logs a warning and keeps the bytes.

## Counting once

A client that gets no answer cannot know whether its batch arrived, so it has to send it again.
Remembering every event ID would find the copies, but a game with 20,000 players online could easily
produce tens of millions of IDs in the two days that events may arrive late.

Instead, each game server numbers its batches and has one batch in flight at a time. If a number is
not higher than the last one from that server, the batch is a copy. This also shows losses: a jump
from 4 to 6 means that batch 5 never arrived, and `/v1/stats` reports it.

**Forgetting old servers.** Roblox servers come and go, so their numbers cannot be kept forever. They
are dropped after 49 hours and 5 minutes of silence. Events older than 48 hours are refused, so by
then every event in a possible copy is too old to be accepted. `sweepSources` in
`internal/state/state.go` has the full argument.

**Snapshots.** Results and log position are saved in one file, which replaces the old one in a single
step. The log before that position is deleted only afterwards. A crash at any point leaves either the
old pair or the new pair, and replaying the log from there gives the same result.

**Order.** Batches from different servers arrive in any order. Updates to a player use only "earliest",
"or" and comparisons, so the order does not change the result. A test shuffles batches 50 times to
check this.

## Measuring retention

Day-N retention is the share of players who joined on one day and played on the Nth day after it. Days
are in UTC. A cohort is judged one hour after its Nth day ends.

**Who is new?** When the service is first installed, everybody looks new, including loyal players, and
the first cohorts would look far too good. The game therefore says who is new. If a player marked as
new was already seen on an earlier day, the player is left out.

**Memory.** A player takes 32 bytes plus the overhead of the map. Visits are 64 bits, one per day since
the first visit, which is enough for day 30.

## Finding drops

Each day is compared with the 28 days before it.

- **Noise.** With 300 new players, retention moves by several points through luck alone. The normal
  range includes this, and also the ordinary day-to-day movement of the game itself.
- **Weekends.** Weekend players behave differently, so the usual difference is measured and corrected.
- **Two tests.** One looks at a single day and finds large drops at once. The other pools three days
  and finds smaller drops that last, which is what a bad update looks like. The first version had
  only the single-day test, and did little better than the rule of thumb in the README. For games
  with 1,000 new players, the second test raised the share of 10% drops caught from 23% to 52%.
- **Drops do not teach the baseline.** Days inside a drop are left out of later predictions. After 14
  days in a row, the drop is accepted as the new normal.
- **Platforms need stronger evidence.** Watching more numbers gives more chances for a false alarm, so
  single platforms must be 3.5 standard deviations below the prediction instead of 3.

The threshold of 3 was picked on simulated games with random seed 1. The README shows seed 2, which
was run once, after the choice. The simulation shares its assumptions with the detector, so a real
game will give more false alarms than the table says. Holidays and one-time events are not modelled.

An alert lists game versions that first appeared around that time. That is a hint, not proof.

## Limits

- One machine. If it is down, clients keep up to 5,000 events each and then drop the oldest.
- Everything is held in memory: about 1 million players used 175 MB.
- A crash of the game server loses the events it has not sent yet, up to about 10 seconds' worth.
- Only "all players" and single platforms are watched. A drop that affects one country is only seen
  if it is large enough to show in those.
- Anyone with the ingest key can send false data. It belongs in Roblox's secrets store, never in a
  client script.

To grow past one machine, split players by hash over several copies of the service, and add up their
cohorts for the report. Batch numbers would then be kept per server and per copy.
