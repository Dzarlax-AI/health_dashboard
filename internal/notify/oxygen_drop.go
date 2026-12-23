package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"time"

	"health-receiver/internal/storage"
)

// Two switches: a held drop is told to everyone, a single low reading only to those
// who ask for it. Some watches read under 90 % every few days without any drop.
const (
	oxygenDropHeldRule   = "oxygen_drop_held"
	oxygenDropSingleRule = "oxygen_drop_single"
)

// oxygenDropEpisode: low readings this close to an already told drop are the same one,
// unless the device showed a normal reading in between.
const oxygenDropEpisode = 3 * time.Hour

// oxygenDropFresh: the person can still measure again to check this reading.
const oxygenDropFresh = 2 * time.Hour

// MaybeFireOxygenDrop tells about a drop of blood oxygen as soon as its reading is on
// the server, at any hour and outside the shared daytime budget. Drops that arrive
// together make one message about the worst of them.
func MaybeFireOxygenDrop(ctx context.Context, db *storage.DB, cfg Config, now time.Time) {
	allowed := map[string]bool{}
	for level, internal := range map[string]string{storage.OxygenDropHeld: oxygenDropHeldRule, storage.OxygenDropSingle: oxygenDropSingleRule} {
		rule := daytimeRuleByInternal(internal)
		value, err := db.GetSettingStrictContext(ctx, DaytimeRuleSettingKey(rule.ID))
		if err != nil {
			log.Printf("oxygen drop: read switch: %v", err)
			return
		}
		allowed[level] = rule.enabled(value)
	}
	if !allowed[storage.OxygenDropHeld] && !allowed[storage.OxygenDropSingle] {
		return
	}
	drops, err := db.OxygenDrops(ctx, now)
	if err != nil {
		log.Printf("oxygen drop: %v", err)
		return
	}
	if len(drops) == 0 {
		return
	}
	told, err := db.OxygenDropsTold(ctx, now.Add(-3*24*time.Hour))
	if err != nil {
		log.Printf("oxygen drop: %v", err)
		return
	}
	pending := untoldOxygenDrops(drops, told, allowed)
	if len(pending) == 0 {
		return
	}
	loc := cfg.location()
	worst := worstOxygenDrop(pending)
	// Each drop is remembered on its own: one span over a night would hide a drop
	// that arrives later from its middle.
	covered := make([]storage.OxygenDropTold, len(pending))
	for i, d := range pending {
		covered[i] = storage.OxygenDropTold{Level: d.Level, From: d.From, To: d.To}
	}
	snapshot, err := json.Marshal(map[string]any{"oxygen_drops": covered})
	if err != nil {
		return
	}
	key := fmt.Sprintf("%s:%s:%d", storage.OxygenDropNudge, worst.Level, worst.To.Unix())
	h := storage.ReportHistory{Kind: "proactive", LocalDate: now.In(loc).Format(time.DateOnly), Timezone: loc.String(), Language: cfg.Lang,
		PlainBody: formatOxygenDrop(worst, lowOxygenReadings(drops), cfg.Lang, now, loc), Context: snapshot, FallbackReason: storage.OxygenDropNudge}
	if _, _, err := db.PublishProactiveToInbox(ctx, &h, "nudge:"+key, "proactive:"+key, nil, now, loc, storage.InboxKindNudge, 8*time.Hour); err != nil {
		log.Printf("oxygen drop: publish inbox: %v", err)
	}
}

// untoldOxygenDrops keeps the drops that are switched on and no message covers. A told
// drop goes on for as long as low readings follow it without a normal one; the first
// drop after a normal reading is new. A held drop is new even where only a single
// reading was told. drops are ordered by their last reading.
func untoldOxygenDrops(drops []storage.OxygenDrop, told []storage.OxygenDropTold, allowed map[string]bool) []storage.OxygenDrop {
	told = slices.Clone(told)
	var out []storage.OxygenDrop
	for _, d := range drops {
		covered := !allowed[d.Level]
		for i := range told {
			t := &told[i]
			if t.Level != storage.OxygenDropHeld && d.Level != storage.OxygenDropSingle {
				continue
			}
			if d.To.Before(t.From.Add(-oxygenDropEpisode)) || d.From.After(t.To.Add(oxygenDropEpisode)) || d.Recovered.After(t.To) {
				continue
			}
			covered = true
			if d.To.After(t.To) {
				t.To = d.To
			}
		}
		if !covered {
			out = append(out, d)
		}
	}
	return out
}

// worstOxygenDrop picks what the message speaks about: a held drop first, then the
// lowest and latest.
func worstOxygenDrop(drops []storage.OxygenDrop) storage.OxygenDrop {
	worst := drops[0]
	for _, d := range drops[1:] {
		held, worstHeld := d.Level == storage.OxygenDropHeld, worst.Level == storage.OxygenDropHeld
		if (held && !worstHeld) || (held == worstHeld && d.Low() <= worst.Low()) {
			worst = d
		}
	}
	return worst
}

// lowOxygenReadings counts the readings behind the drops, each once.
func lowOxygenReadings(drops []storage.OxygenDrop) int {
	type reading struct {
		source string
		at     int64
	}
	seen := map[reading]bool{}
	for _, d := range drops {
		seen[reading{d.Source, d.From.UnixNano()}] = true
		seen[reading{d.Source, d.To.UnixNano()}] = true
	}
	return len(seen)
}

type oxygenDropCopy struct {
	heldTitle, singleTitle string
	devices                map[string]string // "" is any other device
	held, single, other    string
	today, yesterday       string
	more                   string
	check, sensor, repeats string
	urgent                 string
}

var oxygenDropTexts = map[string]oxygenDropCopy{
	"en": {
		heldTitle: "Your blood oxygen is staying low", singleTitle: "A low blood oxygen reading",
		devices: map[string]string{"watch": "your watch", "ring": "your ring", "": "your device"},
		held:    "From %[1]s to %[2]s %[3]s showed %[4]d%% and %[5]d%%.", single: "At %[1]s %[2]s showed %[3]d%%.",
		other: "Around the same time %s showed %d%%.", today: "%s", yesterday: "%s yesterday",
		more:   "Readings like this in the last day: %d.",
		check:  "Sit still for a few minutes and measure again.",
		sensor: "A single low reading is often a sensor error.", repeats: "If this keeps happening, show the readings to a doctor.",
		urgent: "If it is hard to breathe or your chest hurts, call emergency services now.",
	},
	"ru": {
		heldTitle: "Кислород держится низким", singleTitle: "Низкий замер кислорода",
		devices: map[string]string{"watch": "часы показали", "ring": "кольцо показало", "": "датчик показал"},
		held:    "С %[1]s до %[2]s %[3]s %[4]d%% и %[5]d%%.", single: "В %[1]s %[2]s %[3]d%%.",
		other: "Примерно в то же время %s %d%%.", today: "%s", yesterday: "%s вчера",
		more:   "Таких замеров за сутки: %d.",
		check:  "Посиди спокойно несколько минут и измерь ещё раз.",
		sensor: "Один низкий замер часто бывает ошибкой датчика.", repeats: "Если это повторяется, покажи замеры врачу.",
		urgent: "Если тяжело дышать или болит в груди, сразу звони в скорую.",
	},
	"sr": {
		heldTitle: "Kiseonik ostaje nizak", singleTitle: "Nizak izmereni kiseonik",
		devices: map[string]string{"watch": "sat je pokazao", "ring": "prsten je pokazao", "": "senzor je pokazao"},
		held:    "Od %[1]s do %[2]s %[3]s %[4]d%% i %[5]d%%.", single: "U %[1]s %[2]s %[3]d%%.",
		other: "Otprilike u isto vreme %s %d%%.", today: "%s", yesterday: "%s juče",
		more:   "Takvih merenja za poslednji dan: %d.",
		check:  "Sedi mirno nekoliko minuta i izmeri ponovo.",
		sensor: "Jedno nisko merenje je često greška senzora.", repeats: "Ako se ponavlja, pokaži merenja lekaru.",
		urgent: "Ako teško dišeš ili te boli u grudima, odmah zovi hitnu pomoć.",
	},
}

func formatOxygenDrop(d storage.OxygenDrop, readings int, lang string, now time.Time, loc *time.Location) string {
	c, ok := oxygenDropTexts[lang]
	if !ok {
		c = oxygenDropTexts["en"]
	}
	device := func(kind string) string {
		if name, ok := c.devices[kind]; ok {
			return name
		}
		return c.devices[""]
	}
	clock := func(t time.Time) string {
		local := t.In(loc)
		form := c.today
		if local.Format(time.DateOnly) != now.In(loc).Format(time.DateOnly) {
			form = c.yesterday
		}
		return fmt.Sprintf(form, local.Format("15:04"))
	}
	// Rounded down, so a reading under the limit never shows as the limit.
	percent := func(v float64) int { return int(math.Floor(v)) }
	held, own := d.Level == storage.OxygenDropHeld, 1
	title := c.singleTitle
	fact := fmt.Sprintf(c.single, clock(d.To), device(d.Kind), percent(d.ToQty))
	if held {
		title, own = c.heldTitle, 2
		fact = fmt.Sprintf(c.held, clock(d.From), clock(d.To), device(d.Kind), percent(d.FromQty), percent(d.ToQty))
	}
	lines := []string{title, fact}
	if d.OtherQty != nil {
		lines = append(lines, fmt.Sprintf(c.other, device(d.OtherKind), percent(*d.OtherQty)))
	}
	if readings > own {
		lines = append(lines, fmt.Sprintf(c.more, readings))
	}
	if !held {
		lines = append(lines, c.sensor)
	}
	if now.Sub(d.To) <= oxygenDropFresh {
		lines = append(lines, c.check)
	} else {
		lines = append(lines, c.repeats)
	}
	if held {
		lines = append(lines, c.urgent)
	}
	return strings.Join(lines, "\n")
}
