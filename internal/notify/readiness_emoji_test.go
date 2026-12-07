package notify

import "testing"

// The emoji follows the readiness band (optimal / fair / low), so it changes
// exactly where the band does: 50-59 red->yellow, 75-79 green->yellow.
func TestReadinessEmojiFollowsBand(t *testing.T) {
	cases := map[int]string{
		0:   statusEmoji["low"],
		49:  statusEmoji["low"],
		50:  statusEmoji["fair"],
		59:  statusEmoji["fair"],
		74:  statusEmoji["fair"],
		79:  statusEmoji["fair"],
		80:  statusEmoji["good"],
		100: statusEmoji["good"],
	}
	for score, want := range cases {
		if got := readinessEmoji(score); got != want {
			t.Errorf("readinessEmoji(%d) = %q, want %q", score, got, want)
		}
	}
}
