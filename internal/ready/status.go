package ready

import (
	"context"
	"regexp"

	"github.com/vizkid/rexkit/rex"
)

// Claude keeps the root state at working after a turn ends if a background
// shell remains. Match the whole completion report, never a task title.
var backgroundShells = regexp.MustCompile(`^(1 shell|([2-9]|[1-9][0-9]+) shells) still running$`)

// rexkit's StatusRecord omits msg. Keep the original owner and time so
// callers can still check the process and the gap between requests.
type programReport struct {
	rex.StatusRecord
	Message string `json:"msg"`
}

func rootStatus(records []programReport) *rex.StatusRecord {
	for _, r := range records {
		if r.ID != "" {
			continue
		}
		if r.EffectiveApp == "claude-code" && r.State == "working" && r.Kind == "" && backgroundShells.MatchString(r.Message) {
			r.State = "done"
		}
		return &r.StatusRecord
	}
	return nil
}

func ProgramStatus(ctx context.Context, c rex.Client, session, block string) (*rex.StatusRecord, error) {
	var out struct {
		Records []programReport `json:"records"`
	}
	if err := c.Call(ctx, &out, session, block, "program_status", nil); err != nil {
		return nil, err
	}
	return rootStatus(out.Records), nil
}
