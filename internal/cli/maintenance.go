package cli

import "context"

// expireClosed requires a complete Rex inventory. Any failed read preserves
// all messages, since an unreachable pane may still exist.
func expireClosed(ctx context.Context, env Env) error {
	started := env.Now()
	rc := localRex(env)
	sessions, err := rc.Sessions(ctx)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, s := range sessions {
		blocks, err := rc.Blocks(ctx, s.ID)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			live[b.ID] = true
		}
	}
	st, err := openStore(env)
	if err != nil {
		return err
	}
	_, err = st.ExpireClosed(live, started)
	return err
}
