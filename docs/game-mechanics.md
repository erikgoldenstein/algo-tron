# Game mechanics

Playing rules are defined here. [Matchmaking](matchmaking.md) decides who shares a board; [ratings](ratings.md) explains the results. Gameplay constants live in `game_config.go`; the [architecture source map](architecture.md#source-map) locates other tunables.

## Board

- Several boards can run in parallel; population limits and lobby policies are defined in [matchmaking](matchmaking.md#hard-constraints).
- Coordinates wrap (toroidal): moving off any edge re-enters the opposite edge.
- Every board is an **even-sided square** (`W = H = 2k`). Keeping both dimensions even preserves toroidal checkerboard parity: the grid stays bipartite across wrap boundaries, so every tick flips every player's square color cleanly.
- `fields[x][y]` stores the seat id that owns the cell, or `-1` for empty. The owner's trail (`Seat.trail`) is the authoritative record; `fields` is the per-cell index used by collision resolution.

### Board sizing

Board dimensions follow a two-regime curve (`boardDimension` in `game.go`, constants in `game_config.go`) that meets continuously at **12 players (`24×24`, 48 cells/player)**:

- **Fewer than 12 players (`N < 12`):** classic linear side scaling `W = H = 2N` (`4N` cells/player). This keeps small lobbies, 1v1s, and filler-padded games compact and fast-paced.
- **12 or more players (`N >= 12`):** constant-density even-square scaling `W = H = 2 · round(sqrt(48 · N) / 2)` (`targetCellsPerPlayer = 48`). Under pure `2N × 2N`, space per player grew linearly (`96` cells/player at 24 players, and even more in unlimited named lobbies), turning full boards into sparse, slow marathons. Switching to constant density at `N = 12` caps per-player space near the 12-player sweet spot (`~44–50` cells/player) for every larger board without any jump at the boundary.

| Players (`N`) | Regime | Board (`W×H`) | Total cells | Cells / player |
| ---: | :--- | :--- | ---: | ---: |
| 1 | Classic (`2N`) | `2×2` | 4 | 4.0 |
| 2 | Classic (`2N`) | `4×4` | 16 | 8.0 |
| 3 | Classic (`2N`) | `6×6` | 36 | 12.0 |
| 4 | Classic (`2N`) | `8×8` | 64 | 16.0 |
| 8 | Classic (`2N`) | `16×16` | 256 | 32.0 |
| 11 | Classic (`2N`) | `22×22` | 484 | 44.0 |
| **12** | **Transition** (`2N = √(48N)`) | **`24×24`** | **576** | **48.0** |
| 16 | Constant density (~48 c/p) | `28×28` | 784 | 49.0 |
| 20 | Constant density (~48 c/p) | `30×30` | 900 | 45.0 |
| 24 | Constant density (~48 c/p) | `34×34` | 1,156 | 48.2 |

Bots should always read `width` and `height` from the `game|<w>|<h>|<your_id>` packet rather than inferring player count from `width / 2`.

### Spawns

Players are placed by toroidal rejection sampling (`sampleSpawns`) rather than a fixed diagonal:

- **Mixed checkerboard parity:** every game places exactly `floor(N/2)` players on even squares (`(x + y) % 2 == 0`) and `ceil(N/2)` players on odd squares (`(x + y) % 2 == 1`), shuffled across seats. (A diagonal `(2i, 2i)` start placed every player on an even square, eliminating parity asymmetry and making openings repetitive.)
- **Minimum pairwise spacing:** every pair of spawns starts at least `dMin` apart in toroidal Manhattan distance (`targetSpawnDistance`):
  - `N >= 5` (`≥ 20` cells/player): `dMin = max(4, floor(sqrt(W*H/N)/2))` — guaranteeing no tick-0 collisions (earliest head-on is tick 1, earliest adjacent swap is tick 2).
  - `N = 2..4` (compact classic boards): `dMin = 3`, the tightest balanced spacing that avoids immediate neighbor spawns without forcing a rigid lattice on `4×4`–`8×8` boards.
  - `N = 1`: single random square.
- No two spawns ever collide; if a custom board is too cramped for `dMin`, the sampler relaxes `dMin` down to `2` and ultimately falls back to distinct parity-balanced cells.

## Tick rate

| Constant              | Value | Meaning                                          |
|-----------------------|-------|--------------------------------------------------|
| `baseTickrate`        | 1     | Ticks/second at game start.                      |
| `maxTickrate`         | 10    | Upper cap on ticks/second (100 ms/tick floor).   |
| `tickIncreaseSeconds` | 10    | Add +1 tick/sec for every 10s of game time.      |
| `firstTickGrace`      | 1s    | Extra time before a game's first tick.           |

So a game at second 30 runs at 4 tps; at second 90 it reaches and holds at 10 tps. The interval is recomputed at the top of every `Game.run` iteration and stored in that game's `tickNs` atomic; the per-packet throttle uses the player's own board's interval. The first tick fires one interval *plus* `firstTickGrace` after the start frame, so a bot with a slow first move (model warm-up, cold caches) isn't immediately processed as a missing move.

## Move resolution (one tick)

Before the steps below, two filler-bot phases run first each tick (no-ops when no filler bot is seated; see [filler bots](matchmaking.md#filler-bots)): the seated filler bots pick their move (`applyBotMovesLocked`), then any filler bot the matchmaker no longer needs is killed (`killRequestedBotsLocked`, death reason `bot_removed`).

1. Kill disconnected. Any player whose TCP connection dropped during the tick is marked dead. Their seat remains long enough to resolve the disconnect; account cleanup follows the [account lifecycle](accounts.md).
2. Read moves (two phases). First, each alive player's queued direction is consumed (replaced with `MoveNone`). A valid direction resets that seat's consecutive-invalid counter and becomes its remembered direction. If no valid direction is queued, the server counts one invalid operation: if that exhausts the consecutive or cumulative budget, the player is immediately kicked with `ERROR_INVALID_MOVE_LIMIT` and their trail is cleared from `fields` before any fallback or movement runs (so seat order never biases fallback); otherwise the server sends `ERROR_NO_MOVE`.

   Second, for seats still alive with no queued move (the first two consecutive invalid operations), the server assists deterministically against the clean post-kick board: it repeats the last valid direction when that adjacent cell is free; otherwise it scans clockwise from that direction for the first free cell. A seat with no previous valid direction starts at `up`, then scans `right`, `down`, `left`. If every adjacent cell is blocked, `up` remains the collision fallback.

   Each seat has a cumulative invalid-operation budget of `max(invalidMoveBaseLimit, ceil(invalidMovePercentOfTicks% × current tick count))` (currently `max(5, ceil(10% × current tick count))`) evaluated before the current tick. Exceeding that budget kicks the player with `ERROR_INVALID_MOVE_LIMIT`; valid moves reset only the consecutive counter, not the cumulative total. The budget applies to ticks resolved without a valid queued direction, which covers missing and malformed input under the current line protocol.
3. Step. Each alive player moves one cell in the queued direction, with modular wrap.
4. Collisions.

   - If the destination cell is empty, the player claims it.
   - If another player also moved into this same cell this tick (not a standing trail), both die (head-on). Swapping positions instead hits the trails in the two previously occupied cells.
   - Otherwise the moving player dies and the trail owner survives.
5. Process dead. Dead players' trails are cleared from `fields` (only cells they still own, to avoid erasing cells that another player has reclaimed mid-tick). Each gets `lose|<wins>|<losses>` and immediately re-enters the matchmaking queue ([matchmaking.md](matchmaking.md)). Their dead seat stays in this game for the rating math at game end.
6. End check. Game ends when:

   - Only one player ever joined and they died, or
   - Two or more players joined and ≤ 1 are alive.

Results and rolling win/loss counts are defined in [ratings](ratings.md). For chat, metadata, and traffic limits see the [bot protocol](bot-protocol.md).
