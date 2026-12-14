package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// load / store round-trip

func testDB(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return &Server{
		players: map[string]*Player{},
		secret:  make([]byte, 32),
		db:      db,
	}
}

func TestLoadStoreRoundTrip(t *testing.T) {
	s := testDB(t)
	now := time.Now().UnixMilli()
	firstSeen := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	lastSeen := time.Now().Add(-time.Hour).Truncate(time.Second)
	s.players["alice"] = &Player{
		Username:  "alice",
		PwHash:    hashPassword(s.secret, "pass"),
		Bio:       map[string]string{"contact": "mail@erik.gdn", "src": "https://github.com/erikgoldenstein/tron-bot"},
		Elo:       1234.5,
		FirstSeen: firstSeen,
		LastSeen:  lastSeen,
		ScoreHistory: []Score{
			{Type: 1, Time: now},
			{Type: 0, Time: now},
		},
	}
	s.store()

	s.players = map[string]*Player{}
	s.load()

	p := s.players["alice"]
	if p == nil {
		t.Fatal("alice not found after load")
	}
	if p.Elo != 1234.5 {
		t.Errorf("Elo = %v, want 1234.5", p.Elo)
	}
	if len(p.ScoreHistory) != 2 {
		t.Errorf("ScoreHistory len = %d, want 2", len(p.ScoreHistory))
	}
	if p.PwHash != hashPassword(s.secret, "pass") {
		t.Error("PwHash mismatch after round-trip")
	}
	if p.Bio["contact"] != "mail@erik.gdn" || p.Bio["src"] != "https://github.com/erikgoldenstein/tron-bot" {
		t.Errorf("Bio = %#v, want contact and src metadata", p.Bio)
	}
	if !p.LastSeen.Equal(lastSeen) {
		t.Errorf("LastSeen = %v, want %v", p.LastSeen, lastSeen)
	}
	if !p.FirstSeen.Equal(firstSeen) {
		t.Errorf("FirstSeen = %v, want %v", p.FirstSeen, firstSeen)
	}
}

func TestOpenDBPurgesLegacyPasswordlessRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	uid := "transient-uuid"
	if _, err := db.Exec(`INSERT INTO players (username, version, pw_hash, elo, score_history, bio, ts_mu, ts_sigma, first_seen_unix, last_seen_unix, uuid) VALUES ('anonymous', 'v1', '', 1600, '[]', '{}', 900, 1, 1, 1, ?)`, uid); err != nil {
		t.Fatalf("insert player: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO players_archive (uuid, username, version, pw_hash, elo, score_history, bio, ts_mu, ts_sigma, first_seen_unix, last_seen_unix, archived_at_unix) VALUES (?, 'anonymous', 'v1', '', 0, '[]', '{}', 0, 0, 1, 1, 1)`, uid); err != nil {
		t.Fatalf("insert archive: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO player_ips (uuid, ip_hash, family, first_seen_unix, last_seen_unix) VALUES (?, 'ip', 'ipv4', 1, 1)`, uid); err != nil {
		t.Fatalf("insert ip: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO game_participants (game_id, board_index, uuid, username, version, won, death_reason, elo, ts_mu, ts_sigma, ended_unix_ms) VALUES ('g', 1, ?, 'anonymous', 'v1', 1, '', 0, 0, 0, 1)`, uid); err != nil {
		t.Fatalf("insert game row: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO game_participants_archive (game_id, board_index, uuid, username, version, won, death_reason, elo, ts_mu, ts_sigma, ended_unix_ms) VALUES ('g', 1, ?, 'anonymous', 'v1', 1, '', 0, 0, 0, 1)`, uid); err != nil {
		t.Fatalf("insert archive game row: %v", err)
	}
	db.Close()

	db, err = openDB(path)
	if err != nil {
		t.Fatalf("reopenDB: %v", err)
	}
	defer db.Close()
	for _, table := range []string{"players", "players_archive", "player_ips", "game_participants", "game_participants_archive"} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE uuid = ?", uid).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Errorf("%s retained %d legacy passwordless rows", table, count)
		}
	}
}

func TestLoadStoreTrueSkillRoundTrip(t *testing.T) {
	s := testDB(t)
	s.players["alice"] = &Player{
		Username: "alice",
		PwHash:   hashPassword(s.secret, "pass"),
		Elo:      1000,
		TsMu:     27.5,
		TsSigma:  6.25,
	}
	s.store()

	s.players = map[string]*Player{}
	s.load()

	p := s.players["alice"]
	if p == nil {
		t.Fatal("alice not found after load")
	}
	if p.TsMu != 27.5 {
		t.Errorf("TsMu = %v, want 27.5", p.TsMu)
	}
	if p.TsSigma != 6.25 {
		t.Errorf("TsSigma = %v, want 6.25", p.TsSigma)
	}
}

func TestLoadStoreMultiplePlayers(t *testing.T) {
	s := testDB(t)
	now := time.Now().UnixMilli()
	for _, name := range []string{"a", "b", "c"} {
		s.players[name] = &Player{
			Username:     name,
			PwHash:       hashPassword(s.secret, name),
			Elo:          1000,
			ScoreHistory: []Score{{Type: 1, Time: now}},
		}
	}
	s.store()

	s.players = map[string]*Player{}
	s.load()

	for _, name := range []string{"a", "b", "c"} {
		if s.players[name] == nil {
			t.Errorf("player %q not found after load", name)
		}
	}
}

func TestLoadStoreMultipleVersions(t *testing.T) {
	s := testDB(t)
	s.players[playerKey("alice", "v1")] = &Player{Username: "alice", Version: "v1", PwHash: "h1", Elo: 1100}
	s.players[playerKey("alice", "v2")] = &Player{Username: "alice", Version: "v2", PwHash: "h1", Elo: 1200}
	s.store()

	s.players = map[string]*Player{}
	s.load()
	if p := s.players[playerKey("alice", "v1")]; p == nil || p.Elo != 1100 {
		t.Fatalf("v1 career after reload = %+v, want elo 1100", p)
	}
	if p := s.players[playerKey("alice", "v2")]; p == nil || p.Elo != 1200 {
		t.Fatalf("v2 career after reload = %+v, want elo 1200", p)
	}
}

func TestOpenDBMigratesLegacyUsernamePrimaryKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	_, err = legacy.Exec(`CREATE TABLE players (
		username TEXT PRIMARY KEY, pw_hash TEXT NOT NULL, elo REAL NOT NULL DEFAULT 1000,
		score_history TEXT NOT NULL DEFAULT '[]', ts_mu REAL NOT NULL DEFAULT 0,
		ts_sigma REAL NOT NULL DEFAULT 0, last_seen_unix INTEGER NOT NULL DEFAULT 0,
		uuid TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		legacy.Close()
		t.Fatalf("create legacy schema: %v", err)
	}
	if _, err := legacy.Exec(`INSERT INTO players (username, pw_hash, uuid) VALUES ('alice', 'h', 'u1')`); err != nil {
		legacy.Close()
		t.Fatalf("insert legacy row: %v", err)
	}
	legacy.Close()

	db, err := openDB(path)
	if err != nil {
		t.Fatalf("migrate legacy db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO players (username, version, pw_hash, uuid) VALUES ('alice', 'v2', 'h', 'u2')`); err != nil {
		t.Fatalf("insert second version after migration: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM players WHERE username = 'alice'`).Scan(&count); err != nil {
		t.Fatalf("count migrated rows: %v", err)
	}
	if count != 2 {
		t.Fatalf("migrated alice rows = %d, want 2", count)
	}
	var firstSeen int64
	if err := db.QueryRow(`SELECT first_seen_unix FROM players WHERE username = 'alice' AND version = ''`).Scan(&firstSeen); err != nil {
		t.Fatalf("read migrated first-seen timestamp: %v", err)
	}
	if firstSeen == 0 {
		t.Fatal("migrated legacy career has no first-seen timestamp")
	}
}

func TestLoadSetsDefaultElo(t *testing.T) {
	s := testDB(t)
	// Insert a row with elo=0 to simulate a legacy record
	_, err := s.db.Exec(`INSERT INTO players (username, pw_hash, elo, score_history) VALUES ('bob', 'hash', 0, '[]')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	s.load()
	if p := s.players["bob"]; p == nil {
		t.Fatal("bob not found")
	} else if p.Elo != 1000 {
		t.Errorf("Elo = %v, want 1000 (default for zero)", p.Elo)
	}
}

func TestLoadInitializesTrueSkill(t *testing.T) {
	s := testDB(t)
	// Rows from before TrueSkill tracking have ts_sigma = 0; they must get
	// the (mu0, sigma0) defaults so matchmaking can sort by TsMu right away.
	_, err := s.db.Exec(`INSERT INTO players (username, pw_hash, elo, score_history) VALUES ('bob', 'hash', 1000, '[]')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	s.load()
	p := s.players["bob"]
	if p == nil {
		t.Fatal("bob not found")
	}
	if p.TsMu != tsMu0 || p.TsSigma != tsSigma0 {
		t.Errorf("TsMu/TsSigma = %v/%v, want %v/%v", p.TsMu, p.TsSigma, tsMu0, tsSigma0)
	}
}

func TestLoadPersistsGeneratedUUID(t *testing.T) {
	s := testDB(t)
	_, err := s.db.Exec(`INSERT INTO players (username, pw_hash, elo, score_history, uuid) VALUES ('legacy', 'hash', 1000, '[]', '')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	s.load()
	first := s.players["legacy"].UUID
	if first == "" {
		t.Fatal("legacy player did not get uuid")
	}
	s.players = map[string]*Player{}
	s.load()
	if got := s.players["legacy"].UUID; got != first {
		t.Fatalf("uuid = %q after reload, want stable %q", got, first)
	}
}

// dirty-player tracking

// storedUsernames returns the usernames currently present in the players
// table, for asserting which rows a store actually wrote.
func storedUsernames(t *testing.T, s *Server) map[string]bool {
	t.Helper()
	rows, err := s.db.Query(`SELECT username FROM players`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[name] = true
	}
	return got
}

func TestStoreDirtyWritesOnlyDirtyPlayers(t *testing.T) {
	s := testDB(t)
	alice := &Player{Username: "alice", PwHash: "h", Elo: 1100}
	bob := &Player{Username: "bob", PwHash: "h", Elo: 1200}
	s.players = map[string]*Player{"alice": alice, "bob": bob}
	s.mu.Lock()
	s.markDirtyLocked(alice)
	s.mu.Unlock()

	s.storeDirtyOnce()

	got := storedUsernames(t, s)
	if !got["alice"] || got["bob"] {
		t.Fatalf("stored = %v, want only alice", got)
	}
	if len(s.dirty) != 0 {
		t.Fatalf("dirty not drained: %d entries", len(s.dirty))
	}
	s.storeDirtyOnce() // empty drain must be a no-op, not an error
}

func TestStoreDirtyRemarksOnFailure(t *testing.T) {
	s := testDB(t)
	alice := &Player{Username: "alice", PwHash: "h", Elo: 1100}
	s.players = map[string]*Player{"alice": alice}
	s.mu.Lock()
	s.markDirtyLocked(alice)
	s.mu.Unlock()
	s.db.Close() // forces the transaction to fail

	s.storeDirtyOnce()

	if _, ok := s.dirty[alice]; !ok {
		t.Fatal("alice not re-marked dirty after failed store")
	}
}

func TestScoreRecordingMarksDirty(t *testing.T) {
	s := testDB(t)
	alice := &Player{Username: "alice", PwHash: "h", Elo: 1000}
	s.players = map[string]*Player{"alice": alice}
	g := &Game{server: s, id: "test", deathTick: map[*Seat]int{}}
	st := &Seat{player: alice, game: g, id: 0, alive: true}
	g.seats = append(g.seats, st)

	st.loseLocked()

	if _, ok := s.dirty[alice]; !ok {
		t.Fatal("losing a game did not mark the player dirty")
	}
}

// The seat-loop re-mark in endGameLocked is what gets the *patched* elo to
// disk: the death-time mark from loseLocked may already have been drained by
// a store before the game ends. Removing that re-mark (it looks redundant
// next to recordScoreLocked) would silently persist pre-patch elos.
func TestGameEndPersistsPatchedElo(t *testing.T) {
	s := testServer(t)
	w, _ := testPlayer("w")
	l, _ := testPlayer("l")
	_, c1 := mustPipe(t)
	_, c2 := mustPipe(t)
	w.conn, l.conn = c1, c2
	s.players["w"], s.players["l"] = w, l
	g := makeGame(s, []*Player{w, l})
	s.games = []*Game{g}

	// l dies; a store drains the death-time dirty mark before game end.
	lSeat := g.seats[1]
	g.markDeadLocked(lSeat, deathReasonCollision)
	g.removeFromFields(lSeat)
	s.releaseSeatLocked(lSeat)
	lSeat.loseLocked()
	s.storeDirtyOnce()

	s.endGameLocked(g, g.aliveLocked())
	patched := l.ScoreHistory[0].Elo
	s.storeDirtyOnce()

	s.players = map[string]*Player{}
	s.load()
	pl := s.players["l"]
	if pl == nil {
		t.Fatal("l not persisted after game end")
	}
	if len(pl.ScoreHistory) == 0 || pl.ScoreHistory[0].Elo != patched {
		t.Fatalf("persisted death-entry elo = %+v, want %v", pl.ScoreHistory, patched)
	}
}

func TestJoinMarksNewAccountDirty(t *testing.T) {
	s := testServer(t)
	client, server := mustPipe(t)
	go s.handleConn(server, false)

	br := bufio.NewReader(client)
	drainMotd(t, br)
	if _, err := client.Write([]byte("join|carol|pw\n")); err != nil {
		t.Fatalf("write join: %v", err)
	}
	go io.Copy(io.Discard, br) // drain so the server side never blocks

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		p := s.players["carol"]
		_, dirty := s.dirty[p]
		s.mu.Unlock()
		if p != nil && dirty {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("new account was not marked dirty after join")
}

func TestInactiveAccountPasswordCanReset(t *testing.T) {
	s := testServer(t)
	oldHash := hashPassword(s.secret, "old")
	newHash := hashPassword(s.secret, "new")
	p := &Player{
		Username: "carol",
		PwHash:   oldHash,
		Elo:      1000,
		TsMu:     tsMu0,
		TsSigma:  tsSigma0,
		LastSeen: time.Now().Add(-accountPasswordResetAfter - time.Hour),
	}
	s.players["carol"] = p

	client, server := mustPipe(t)
	go s.handleConn(server, false)
	br := bufio.NewReader(client)
	drainMotd(t, br)
	if _, err := client.Write([]byte("join|carol|new\n")); err != nil {
		t.Fatalf("write join: %v", err)
	}
	go io.Copy(io.Discard, br)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		gotHash := p.PwHash
		lastSeen := p.LastSeen
		_, dirty := s.dirty[p]
		s.mu.Unlock()
		if gotHash == newHash && lastSeen.After(time.Now().Add(-time.Minute)) && dirty {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("inactive account password was not reset on join")
}

func TestIdleTakeoverResetsStatsAndArchives(t *testing.T) {
	s := testServer(t)
	oldHash := hashPassword(s.secret, "old")
	newHash := hashPassword(s.secret, "new")
	p := &Player{
		Username:     "carol",
		PwHash:       oldHash,
		Elo:          1500,
		TsMu:         400,
		TsSigma:      20,
		ScoreHistory: []Score{{Type: 1, Time: time.Now().UnixMilli(), Elo: 1500}},
		LastSeen:     time.Now().Add(-accountPasswordResetAfter - time.Hour),
	}
	s.players["carol"] = p

	client, server := mustPipe(t)
	go s.handleConn(server, false)
	br := bufio.NewReader(client)
	drainMotd(t, br)
	if _, err := client.Write([]byte("join|carol|new\n")); err != nil {
		t.Fatalf("write join: %v", err)
	}
	go io.Copy(io.Discard, br)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		reset := p.PwHash == newHash && p.Elo == 1000 &&
			p.TsMu == tsMu0 && p.TsSigma == tsSigma0 && len(p.ScoreHistory) == 0
		s.mu.Unlock()
		var n int
		var elo float64
		_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(elo), 0) FROM players_archive WHERE username = 'carol'`).Scan(&n, &elo)
		if reset && n == 0 && elo == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("idle recovery did not reset stats and purge the old career")
}

func TestIdleRecoveryRemovesAllOldLiveVersionsBeforeRestart(t *testing.T) {
	s := testDB(t)
	now := time.Now()
	for _, version := range []string{"v1", "v2"} {
		s.players[playerKey("carol", version)] = &Player{
			Username: "carol", Version: version, UUID: "old-" + version,
			PwHash: "old", Elo: 1200, TsMu: tsMu0, TsSigma: tsSigma0,
			FirstSeen: now.Add(-365 * 24 * time.Hour), LastSeen: now.Add(-accountPasswordResetAfter - time.Hour),
		}
	}
	s.store()

	s.mu.Lock()
	p, reset := s.resetAccountLocked("carol", "v3", "new", now)
	replacement := snapshotRow(p)
	s.mu.Unlock()
	if !reset || !resetAccountRows(s.db, "carol", replacement) {
		t.Fatal("resetAccountRows failed")
	}

	s.players = map[string]*Player{}
	s.load()
	if len(s.players) != 1 || s.players[playerKey("carol", "v3")] == nil {
		t.Fatalf("live careers after restart = %#v", s.players)
	}
	var live int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM players WHERE username = 'carol'`).Scan(&live); err != nil {
		t.Fatalf("count live careers: %v", err)
	}
	if live != 1 {
		t.Fatalf("live database careers = %d, want 1", live)
	}
}

func TestPruneIdleAccountsPurges(t *testing.T) {
	s := testDB(t)
	s.players["old"] = &Player{Username: "old", PwHash: "h", Elo: 1200, TsMu: tsMu0, TsSigma: tsSigma0,
		UUID:     "old-uuid",
		LastSeen: time.Now().Add(-accountPruneAfter - time.Hour)}
	s.players["fresh"] = &Player{Username: "fresh", PwHash: "h", Elo: 1100, TsMu: tsMu0, TsSigma: tsSigma0,
		LastSeen: time.Now()}
	s.store()
	oldUnix := time.Now().Add(-accountPruneAfter - time.Hour).UnixMilli()
	if _, err := s.db.Exec(`INSERT INTO player_ips (uuid, ip_hash, family, first_seen_unix, last_seen_unix) VALUES ('old-uuid', 'ip', 'ipv4', ?, ?)`, oldUnix/1000, oldUnix/1000); err != nil {
		t.Fatalf("insert old IP: %v", err)
	}
	for _, table := range []string{"game_participants", "game_participants_archive"} {
		if _, err := s.db.Exec("INSERT INTO "+table+" (game_id, board_index, uuid, username, version, won, death_reason, elo, ts_mu, ts_sigma, ended_unix_ms) VALUES ('old-game', 1, 'old-uuid', 'old', 'v1', 0, '', 1200, 300, 20, ?)", oldUnix); err != nil {
			t.Fatalf("insert old history in %s: %v", table, err)
		}
	}

	pruneIdleAccounts(s.db, time.Now().Add(-accountPruneAfter).Unix())

	s.players = map[string]*Player{}
	s.load()
	if s.players["old"] != nil {
		t.Error("idle account still in live table after prune")
	}
	if s.players["fresh"] == nil {
		t.Error("active account was pruned")
	}
	var n int
	var elo float64
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(elo), 0) FROM players_archive WHERE username = 'old'`).Scan(&n, &elo); err != nil {
		t.Fatalf("archive query: %v", err)
	}
	if n != 0 || elo != 0 {
		t.Errorf("archive row count = %d elo = %v, want no archived row", n, elo)
	}
	for _, table := range []string{"player_ips", "game_participants", "game_participants_archive"} {
		if got := countRows(t, s, table); got != 0 {
			t.Errorf("%s rows = %d, want expired data purged", table, got)
		}
	}
}

func TestRecentAccountRejectsWrongPassword(t *testing.T) {
	s := testServer(t)
	oldHash := hashPassword(s.secret, "old")
	p := &Player{
		Username: "carol",
		PwHash:   oldHash,
		Elo:      1000,
		TsMu:     tsMu0,
		TsSigma:  tsSigma0,
		LastSeen: time.Now().Add(-accountPasswordResetAfter + time.Hour),
	}
	s.players["carol"] = p

	client, server := mustPipe(t)
	go s.handleConn(server, false)
	br := bufio.NewReader(client)
	drainMotd(t, br)
	if _, err := client.Write([]byte("join|carol|new\n")); err != nil {
		t.Fatalf("write join: %v", err)
	}
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read error: %v", err)
	}
	if !strings.Contains(line, "ERROR_WRONG_PASSWORD") {
		t.Fatalf("response = %q, want ERROR_WRONG_PASSWORD", line)
	}
	if p.PwHash != oldHash {
		t.Fatal("recent account password changed after wrong-password join")
	}
}

func TestConnectedAccountRejectsPasswordReset(t *testing.T) {
	s := testServer(t)
	oldHash := hashPassword(s.secret, "old")
	p := &Player{
		Username: "carol",
		PwHash:   oldHash,
		Elo:      1000,
		TsMu:     tsMu0,
		TsSigma:  tsSigma0,
		LastSeen: time.Now().Add(-accountPasswordResetAfter - time.Hour),
	}
	_, activeConn := mustPipe(t)
	p.conn = activeConn
	s.players["carol"] = p

	client, server := mustPipe(t)
	go s.handleConn(server, false)
	br := bufio.NewReader(client)
	drainMotd(t, br)
	if _, err := client.Write([]byte("join|carol|new\n")); err != nil {
		t.Fatalf("write join: %v", err)
	}
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read error: %v", err)
	}
	if !strings.Contains(line, "ERROR_WRONG_PASSWORD") {
		t.Fatalf("response = %q, want ERROR_WRONG_PASSWORD", line)
	}
	if p.PwHash != oldHash {
		t.Fatal("connected account password changed after wrong-password join")
	}
}

func TestStoreIsIdempotent(t *testing.T) {
	s := testDB(t)
	now := time.Now().UnixMilli()
	s.players["alice"] = &Player{Username: "alice", PwHash: "h", Elo: 1000, ScoreHistory: []Score{{Type: 1, Time: now}}}

	s.store()
	s.store() // second store must not error or duplicate

	s.players = map[string]*Player{}
	s.load()
	if s.players["alice"] == nil {
		t.Fatal("alice missing after double store + load")
	}
}

// game-ledger retention / flush

// The retention cutoff must be strictly older than the longest live board
// window (halfyear, see computePeriodEntries) or archiveOldGameParticipants
// would move rows a period board still reads. This guards that invariant so a
// future window change can't silently start eating live leaderboard data.
func TestLedgerRetentionExceedsLongestBoardWindow(t *testing.T) {
	now := time.Now()
	retentionCutoff := now.Add(-gameLedgerRetention)
	halfyearCutoff := now.AddDate(0, -6, 0)
	if !retentionCutoff.Before(halfyearCutoff) {
		t.Fatalf("gameLedgerRetention (%s) must exceed the halfyear board window: retention cutoff %s is not before halfyear cutoff %s",
			gameLedgerRetention, retentionCutoff, halfyearCutoff)
	}
}

func TestPruneOldGameParticipantArchiveUsesHistoryRange(t *testing.T) {
	s := testDB(t)
	now := time.Now().UnixMilli()
	for i, ended := range []int64{now - historyMaxRange.Milliseconds() - 1, now - historyMaxRange.Milliseconds() + 1} {
		if _, err := s.db.Exec(`INSERT INTO game_participants_archive
			(game_id, board_index, uuid, username, version, won, death_reason, elo, ts_mu, ts_sigma, ended_unix_ms)
			VALUES (?, 1, 'uuid', 'alice', 'v1', 0, '', 1000, 300, 20, ?)`, fmt.Sprintf("archive-%d", i), ended); err != nil {
			t.Fatalf("insert archive row: %v", err)
		}
	}
	pruneOldGameParticipantArchive(s.db, now-historyMaxRange.Milliseconds())
	if got := countRows(t, s, "game_participants_archive"); got != 1 {
		t.Fatalf("archive rows = %d, want 1 recent row", got)
	}
}

func TestPurgeOldScoreHistory(t *testing.T) {
	s := testDB(t)
	now := time.Now().UnixMilli()
	s.players["alice"] = &Player{
		Username: "alice", Version: "v1", PwHash: "h",
		ScoreHistory: []Score{{Type: 1, Time: now - accountPruneAfter.Milliseconds() - 1}, {Type: 0, Time: now}},
	}
	s.store()

	if !purgeOldScoreHistory(s.db, now-accountPruneAfter.Milliseconds()) {
		t.Fatal("purgeOldScoreHistory failed")
	}
	var encoded string
	if err := s.db.QueryRow(`SELECT score_history FROM players WHERE username = 'alice'`).Scan(&encoded); err != nil {
		t.Fatalf("read score history: %v", err)
	}
	var scores []Score
	if err := json.Unmarshal([]byte(encoded), &scores); err != nil {
		t.Fatalf("decode score history: %v", err)
	}
	if len(scores) != 1 || scores[0].Type != 0 {
		t.Fatalf("scores after purge = %+v, want only recent score", scores)
	}

	// A reclaimed username existing in both players and players_archive must
	// keep each table's remaining score history distinct.
	oldTime := now - accountPruneAfter.Milliseconds() - 10
	activeHist, _ := json.Marshal([]Score{{Type: 1, Time: oldTime}, {Type: 1, Time: now, Elo: 1500}})
	archiveHist, _ := json.Marshal([]Score{{Type: 0, Time: oldTime}, {Type: 0, Time: now, Elo: 900}})
	if _, err := s.db.Exec(`UPDATE players SET score_history = ? WHERE username = 'alice'`, string(activeHist)); err != nil {
		t.Fatalf("update active history: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO players_archive (uuid, username, version, pw_hash, elo, score_history, bio, ts_mu, ts_sigma, first_seen_unix, last_seen_unix, archived_at_unix)
		VALUES ('old-u', 'alice', '', 'h0', 900, ?, '{}', 250, 80, 1, 1, 1)`, string(archiveHist)); err != nil {
		t.Fatalf("insert archive row: %v", err)
	}
	if !purgeOldScoreHistory(s.db, now-accountPruneAfter.Milliseconds()) {
		t.Fatal("purgeOldScoreHistory with archive failed")
	}
	var gotActive, gotArchive string
	if err := s.db.QueryRow(`SELECT score_history FROM players WHERE username = 'alice'`).Scan(&gotActive); err != nil {
		t.Fatalf("read active: %v", err)
	}
	if err := s.db.QueryRow(`SELECT score_history FROM players_archive WHERE username = 'alice'`).Scan(&gotArchive); err != nil {
		t.Fatalf("read archive: %v", err)
	}
	var activeScores, archiveScores []Score
	_ = json.Unmarshal([]byte(gotActive), &activeScores)
	_ = json.Unmarshal([]byte(gotArchive), &archiveScores)
	if len(activeScores) != 1 || activeScores[0].Elo != 1500 {
		t.Fatalf("active scores corrupted: %+v", activeScores)
	}
	if len(archiveScores) != 1 || archiveScores[0].Elo != 900 {
		t.Fatalf("archive scores corrupted: %+v", archiveScores)
	}
}

func TestArchiveOldGameParticipants(t *testing.T) {
	s := testDB(t)
	now := time.Now().UnixMilli()
	oldMs := now - (gameLedgerRetention + time.Hour).Milliseconds()
	recentMs := now - time.Hour.Milliseconds()
	if _, err := s.db.Exec(`INSERT INTO game_participants (game_id, board_index, uuid, username, won, death_reason, elo, ts_mu, ts_sigma, ended_unix_ms) VALUES
		('g-old', 1, 'u1', 'alice', 0, 'disconnect', 1000, 25, 8, ?),
		('g-new', 1, 'u2', 'bob', 1, '', 1000, 25, 8, ?)`, oldMs, recentMs); err != nil {
		t.Fatalf("insert: %v", err)
	}

	archiveOldGameParticipants(s.db, now-gameLedgerRetention.Milliseconds())

	if got := countRows(t, s, "game_participants"); got != 1 {
		t.Fatalf("game_participants has %d rows, want 1 (only the recent row)", got)
	}
	if got := countRows(t, s, "game_participants_archive"); got != 1 {
		t.Fatalf("game_participants_archive has %d rows, want 1 (the aged-out row)", got)
	}
	var survivor string
	if err := s.db.QueryRow(`SELECT game_id FROM game_participants`).Scan(&survivor); err != nil {
		t.Fatalf("scan survivor: %v", err)
	}
	if survivor != "g-new" {
		t.Fatalf("surviving hot row = %q, want g-new", survivor)
	}
	var archivedReason string
	if err := s.db.QueryRow(`SELECT death_reason FROM game_participants_archive`).Scan(&archivedReason); err != nil {
		t.Fatalf("scan archive: %v", err)
	}
	if archivedReason != "disconnect" {
		t.Fatalf("archived death_reason = %q, want disconnect (explicit-column copy preserved it)", archivedReason)
	}
}

func TestStoreFlushesPendingGameRows(t *testing.T) {
	s := testDB(t)
	now := time.Now().UnixMilli()
	s.pendingGameRows = []gameParticipantRecord{
		{gameID: "g1", boardIndex: 1, uuid: "u1", username: "alice", won: true, endedUnixMs: now},
		{gameID: "g1", boardIndex: 1, uuid: "u2", username: "bob", deathReason: "disconnect", endedUnixMs: now},
	}

	s.store() // shutdown path must flush buffered ledger rows, not just players

	if s.pendingGameRows != nil {
		t.Fatalf("pendingGameRows not cleared after store: %d rows remain", len(s.pendingGameRows))
	}
	if got := countRows(t, s, "game_participants"); got != 2 {
		t.Fatalf("game_participants has %d rows after store flush, want 2", got)
	}
}

func countRows(t *testing.T, s *Server, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// internal-bot exclusion from persistence

// Filler bots are ephemeral and must never reach the players table; neither
// via the shutdown snapshot (store) nor the incremental dirty flush.
func TestStoreExcludesInternalBots(t *testing.T) {
	s := testDB(t)
	bot := &Player{Username: "bot1", PwHash: "h", InternalBot: true}
	alice := &Player{Username: "alice", PwHash: "h"}
	s.players = map[string]*Player{"bot1": bot, "alice": alice}

	s.store()
	got := storedUsernames(t, s)
	if got["bot1"] {
		t.Error("internal bot was persisted by store()")
	}
	if !got["alice"] {
		t.Error("human player missing after store()")
	}
}

func TestStoreDirtyExcludesInternalBots(t *testing.T) {
	s := testDB(t)
	bot := &Player{Username: "bot1", PwHash: "h", InternalBot: true}
	alice := &Player{Username: "alice", PwHash: "h"}
	s.players = map[string]*Player{"bot1": bot, "alice": alice}
	s.mu.Lock()
	s.markDirtyLocked(bot)
	s.markDirtyLocked(alice)
	s.mu.Unlock()

	s.storeDirtyOnce()

	got := storedUsernames(t, s)
	if got["bot1"] {
		t.Error("internal bot was persisted by storeDirtyOnce()")
	}
	if !got["alice"] {
		t.Error("dirty human player missing after storeDirtyOnce()")
	}
}

// recordPlayerIP upsert

func playerIPRow(t *testing.T, s *Server, uuid string) (count int, first, last int64) {
	t.Helper()
	rows, err := s.db.Query(`SELECT first_seen_unix, last_seen_unix FROM player_ips WHERE uuid = ?`, uuid)
	if err != nil {
		t.Fatalf("query player_ips: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&first, &last); err != nil {
			t.Fatalf("scan: %v", err)
		}
		count++
	}
	return count, first, last
}

func TestRecordPlayerIPUpserts(t *testing.T) {
	s := testDB(t)
	now := time.Now()
	recordPlayerIP(s.db, s.secret, nil, "u1", "1.2.3.4", now)

	count, first, last := playerIPRow(t, s, "u1")
	if count != 1 || first != now.Unix() || last != now.Unix() {
		t.Fatalf("after insert: count=%d first=%d last=%d, want 1/%d/%d", count, first, last, now.Unix(), now.Unix())
	}

	// Same uuid + same canonical IP (here via the mapped form) updates the one
	// row: last_seen advances, first_seen is preserved.
	later := now.Add(time.Hour)
	recordPlayerIP(s.db, s.secret, nil, "u1", "::ffff:1.2.3.4", later)
	count, first, last = playerIPRow(t, s, "u1")
	if count != 1 {
		t.Fatalf("after upsert: count=%d, want 1 (mapped IP must hash to the same row)", count)
	}
	if first != now.Unix() {
		t.Errorf("first_seen = %d, want preserved %d", first, now.Unix())
	}
	if last != later.Unix() {
		t.Errorf("last_seen = %d, want advanced to %d", last, later.Unix())
	}
}

func TestRecordPlayerIPNoOps(t *testing.T) {
	s := testDB(t)
	now := time.Now()
	recordPlayerIP(nil, s.secret, nil, "u1", "1.2.3.4", now) // nil db
	recordPlayerIP(s.db, s.secret, nil, "", "1.2.3.4", now)  // empty uuid
	recordPlayerIP(s.db, s.secret, nil, "u1", "", now)       // empty ip
	if n := countRows(t, s, "player_ips"); n != 0 {
		t.Errorf("player_ips has %d rows, want 0 (all calls should be no-ops)", n)
	}
}

// idle recovery starts a fresh career identity

// Recovery must give the new account a fresh UUID and must not retain the old
// account's live or archived data.
func TestIdleTakeoverAssignsNewUUID(t *testing.T) {
	s := testServer(t)
	oldHash := hashPassword(s.secret, "old")
	p := &Player{
		Username: "carol",
		UUID:     "old-uuid",
		PwHash:   oldHash,
		Elo:      1500,
		LastSeen: time.Now().Add(-accountPasswordResetAfter - time.Hour),
	}
	s.players["carol"] = p

	client, server := mustPipe(t)
	go s.handleConn(server, false)
	br := bufio.NewReader(client)
	drainMotd(t, br)
	if _, err := client.Write([]byte("join|carol|new\n")); err != nil {
		t.Fatalf("write join: %v", err)
	}
	go io.Copy(io.Discard, br)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		newUUID := p.UUID
		s.mu.Unlock()
		var archived int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM players_archive WHERE username = 'carol'`).Scan(&archived)
		if newUUID != "" && newUUID != "old-uuid" && archived == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("recovery did not assign a fresh UUID and purge the old one")
}
