package health

// SleepDurationCaptionRuleVersion names the rule that turns the minutes
// between a night and the personal norm into a caption kind.
const SleepDurationCaptionRuleVersion = "sleep_duration_caption_v1"

// SleepDurationUsualToleranceMinutes is the largest absolute difference, in
// minutes and exclusive, still described as "about as usual".
const SleepDurationUsualToleranceMinutes = 10

// Caption kinds of SleepDurationCaption.
const (
	SleepCaptionUsual = "usual"
	SleepCaptionLess  = "less"
	SleepCaptionMore  = "more"
)

// SleepDurationCaption classifies deltaMinutes (night minus norm): usual when
// |delta| < SleepDurationUsualToleranceMinutes, else less or more.
func SleepDurationCaption(deltaMinutes int) string {
	switch {
	case deltaMinutes > -SleepDurationUsualToleranceMinutes && deltaMinutes < SleepDurationUsualToleranceMinutes:
		return SleepCaptionUsual
	case deltaMinutes < 0:
		return SleepCaptionLess
	default:
		return SleepCaptionMore
	}
}
