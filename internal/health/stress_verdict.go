package health

// Stress v2.2 — verdict-layer flags.
//
// illness_signature and recovery_debt can constrain today's action.
// Archive macros still expose the old rebound column for historical parity.
// Current decisions and explanations omit it.

// flagSet is a tiny helper — avoids repeated linear scans of
// `flags` while keeping the API as a plain []string for JSON / DB
// round-trips.
type flagSet map[string]struct{}

func newFlagSet(flags []string) flagSet {
	s := make(flagSet, len(flags))
	for _, f := range flags {
		s[f] = struct{}{}
	}
	return s
}

func (s flagSet) has(name string) bool {
	_, ok := s[name]
	return ok
}

// AISuppressPushHard returns true when the current flag set
// physiologically contraindicates a "push_hard" recommendation.
// The AI prompt-layer (internal/ai/blocks.go RECOMMENDATION block)
// reads this to inject a "user shows illness / recovery debt — do
// NOT recommend high-intensity training" instruction. The
// energy_guidance_v1 override already covers the dashboard / Telegram surface;
// this guard exists because the AI prose path can drift even when
// the verdict label says active_recovery (model "knows better" and
// suggests a hard session anyway).
func AISuppressPushHard(flags []string) bool {
	set := newFlagSet(flags)
	return set.has("illness_signature") || set.has("recovery_debt")
}
