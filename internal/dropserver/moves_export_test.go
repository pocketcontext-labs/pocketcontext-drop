package dropserver

import "ganigeorgiev.com/pocketbase/pocketbase/core"

var AbortExpiredMovesForTest = abortExpiredMoves

// MoveTickForTest runs one pass of the move timeout loop (runMoveTimeouts).
func MoveTickForTest(app core.App) (int, error) {
	state := agentStateOf(app)
	if !state.resumeOpen(app) {
		return 0, nil
	}
	return abortExpiredMoves(app, state.clock())
}

// ResetAgentRouteLimitsForTest forgets the per-node agent route limiters.
func ResetAgentRouteLimitsForTest(app core.App) {
	s := agentStateOf(app)
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.routes)
}
