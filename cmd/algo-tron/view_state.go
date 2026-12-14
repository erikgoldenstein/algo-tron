package main

import (
	"sort"
	"strconv"
)

func (s *Server) buildInitLocked(watch *Game, sink *viewerSink) *initMsg {
	globalPlayers, globalAlive := s.globalViewerStatsLocked()
	m := &initMsg{
		Type:              "init",
		BuildCommit:       buildCommit,
		ServerInfo:        s.viewState.ServerInfoList,
		ViewInfo:          s.viewState.ViewInfoList,
		Scoreboard:        nil,
		ScoreboardHasMore: false,
		ChartData:         nil,
		LastWinners:       s.viewState.LastWinners,
		Boards:            s.boardListLocked(),
		Lobbies:           s.viewerLobbyNamesLocked(),
		Chat:              s.chatHistoryForLocked(sink),
		GlobalPlayers:     globalPlayers,
		GlobalAlive:       globalAlive,
	}
	if sink != nil && sink.scoreboardScope == "global" {
		if sink.screenMode {
			m.Scoreboard = s.screenScoreboardLocked()
			m.ChartData = buildChartDataLocked(s.players, m.Scoreboard)
		} else {
			m.Scoreboard = s.viewState.Scoreboard
			m.ScoreboardHasMore = s.viewState.ScoreboardHasMore
			m.ChartData = s.viewState.ChartData
		}
	}
	if watch != nil {
		m.Game = buildGameMsgLocked(watch)
	}
	return m
}

func (s *Server) viewerLobbyNamesLocked() []string {
	names := []string{defaultLobbyName}
	for name := range s.lobbies {
		if name != defaultLobbyName {
			names = append(names, name)
		}
	}
	sort.Strings(names[1:])
	return names
}

// globalViewerStatsLocked reports the live TCP population, independent of
// board seats. Dead players may remain in a game's seat list until it ends,
// and connected players may be waiting in matchmaking, so neither of those
// structures is a correct global denominator.
func (s *Server) globalViewerStatsLocked() (players, alive int) {
	for _, p := range s.players {
		if p.conn != nil {
			players++
		}
	}
	for _, g := range s.games {
		g.mu.Lock()
		for _, st := range g.seats {
			if st.alive && st.player.conn != nil {
				alive++
			}
		}
		g.mu.Unlock()
	}
	return players, alive
}

func boardLabel(g *Game, fallback int) string {
	lobby := g.lobby
	if lobby == "" {
		lobby = defaultLobbyName
	}
	if lobby == defaultLobbyName {
		return "board-" + strconv.Itoa(fallback)
	}
	return lobby + "-" + strconv.Itoa(fallback)
}

// boardLabelLocked numbers boards by their current position within a lobby.
// This keeps a lone named-lobby board at lobby-1 instead of carrying a
// lifetime sequence across finished games. Caller holds Server.mu.
func (s *Server) boardLabelLocked(g *Game) string {
	lobby := g.lobby
	if lobby == "" {
		lobby = defaultLobbyName
	}
	position := 0
	for _, other := range s.games {
		otherLobby := other.lobby
		if otherLobby == "" {
			otherLobby = defaultLobbyName
		}
		if otherLobby != lobby {
			continue
		}
		position++
		if other == g {
			return boardLabel(g, position)
		}
	}
	return boardLabel(g, 1)
}

func (s *Server) boardListLocked() []boardMsg {
	versionCounts := s.onlineVersionCountsLocked()
	boards := []boardMsg{}
	for _, g := range s.games {
		g.mu.Lock()
		names := make([]string, 0, len(g.seats))
		for _, st := range g.seats {
			// Follow/autocomplete should resolve live players only. Dead seats
			// remain in the game for scoring, but are no longer on this board
			// for viewing purposes.
			if !st.alive {
				continue
			}
			names = append(names, displayNameWithCounts(st.player, versionCounts))
		}
		boards = append(boards, boardMsg{ID: g.id, Lobby: g.lobby, Label: s.boardLabelLocked(g), Tick: g.tick, Players: len(g.seats), Alive: len(g.aliveLocked()), Names: names})
		g.mu.Unlock()
	}
	return boards
}

// buildGameMsgLocked snapshots one board including full trails. Sent inside
// "init" and as a "game" message whenever a viewer subscribes; per-tick
// deltas update from there. This is the only message that scales with trail
// length. Caller holds Server.mu; the board state is read under g.mu.
func buildGameMsgLocked(g *Game) *gameMsg {
	s := g.server
	versionCounts := s.onlineVersionCountsLocked()
	label := s.boardLabelLocked(g)
	g.mu.Lock()
	m := &gameMsg{ID: g.id, Lobby: g.lobby, Label: label, Width: g.width, Height: g.height}
	players := make([]*Player, 0, len(g.seats))
	for _, st := range g.seats {
		if !st.player.InternalBot {
			players = append(players, st.player)
		}
		m.Players = append(m.Players, playerMsg{
			ID: st.id, Username: st.player.Username, Name: displayNameWithCounts(st.player, versionCounts), Version: versionOf(st.player), Pos: st.pos,
			Moves: append([]Vec2(nil), st.trail...),
			Alive: st.alive, Chat: st.player.Chat, Bio: cloneBio(st.player.Bio),
		})
	}
	g.mu.Unlock()
	// Scoreboard/chart construction is unrelated to the board's mutable
	// simulation state. Keep only the required trail/state copy under g.mu;
	// the potentially larger sorting and history work runs afterward.
	limit := len(players)
	if limit == 0 {
		limit = defaultScoreboardLimit
	}
	m.BoardScoreboard = s.buildScoreboardEntriesLocked(players, "ts", 0, limit)
	s.annotateVersionTagsLocked(m.BoardScoreboard)
	m.BoardChartData = buildChartDataLocked(s.players, m.BoardScoreboard)
	return m
}
