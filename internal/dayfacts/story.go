package dayfacts

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Story is what the days before give to a text about this one.
type Story struct {
	// Nights are the hours of sleep of the device the last night is read from, by
	// days ago; a night without data is absent.
	Nights map[int]float64
	// Yesterday is the kind of yesterday's evening conclusion.
	Yesterday string
	// Workouts of earlier days, the newest first.
	Workouts []PastWorkout
}

type PastWorkout struct {
	Name    string
	DaysAgo int
}

const (
	// nightApart is how many hours from the usual make a night short or long,
	// veryShort very short.
	nightApart = 0.75
	veryShort  = 1.5
	// longBreak is a break in one sport worth telling, in days.
	longBreak = 14
	// sinceDays is how long ago the last such night must be to be worth telling.
	sinceDays = 14
	maxStory  = 4
)

var (
	sleepAdvice = map[string]bool{"bed": true, "recover_sleep": true, "catch_up": true}
	activeDay   = map[string]bool{"enough": true, "recover": true, "recover_sleep": true}
)

type storyWords struct {
	weekly, weeklyLong string
	// ordinals count the weeks of weekly, from the second one on; weeklyLong is for more.
	ordinals                                                              []string
	back, afterLong, yesterdayLong, yesterdayShort                        string
	streak, afterShort, secondShort, shortSince, longSince, twoLong, debt string
	better, worse, again, activeLong, activeShort                         string
	pulseHigh, pulseLow, felt                                             string
	weekdays                                                              [7]string // from Sunday, "on ..."
	months                                                                [12]string
	date                                                                  string // day, month
}

var stories = map[string]storyWords{
	"ru": {
		weekly: "%s %s неделю подряд, и снова %s", ordinals: []string{"вторую", "третью", "четвёртую", "пятую", "шестую", "седьмую"},
		weeklyLong: "%s уже которую неделю подряд, и снова %s", back: "%s: до этого был перерыв в %d %s, вернулся %s",
		afterLong:     "%s: после последних %d раз ночь каждый раз была длинной",
		yesterdayLong: "вчера был %s, и ночь после него длинная", yesterdayShort: "вчера был %s, а ночь после него короткая",
		streak: "коротких ночей подряд: %d", afterShort: "до прошедшей ночи было %d коротких подряд, эта наконец не короткая",
		secondShort: "вторая очень короткая ночь за неделю, прошлая была %s",
		shortSince:  "такой короткой ночи не было с %s", longSince: "такой длинной ночи не было с %s", twoLong: "вторая длинная ночь подряд", debt: "%s ночь была очень короткой, и длинной с тех пор не было",
		better: "вчера был совет лечь раньше, а когда был отбой, неизвестно; эта ночь вышла заметно длиннее предыдущей", worse: "вчера был совет лечь раньше, а когда был отбой, неизвестно; ночь получилась короткой",
		again:      "вчера был совет лечь раньше, а когда был отбой, неизвестно; и эта ночь получилась короткой",
		activeLong: "вчера был очень активный день, а ночь после него длинная", activeShort: "вчера был очень активный день, а ночь после него короткая",
		pulseHigh: "%s: пульс был намного выше, чем обычно", pulseLow: "%s: пульс был намного ниже, чем обычно",
		felt:     "самочувствие вчера: %s, сегодня: %s",
		weekdays: [7]string{"в воскресенье", "в понедельник", "во вторник", "в среду", "в четверг", "в пятницу", "в субботу"},
		months:   [12]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"},
		date:     "%d %s",
	},
	"en": {
		weekly: "%s for the %s week in a row, again %s", ordinals: []string{"second", "third", "fourth", "fifth", "sixth", "seventh"},
		weeklyLong: "%s week after week, again %s", back: "%s: before that there was a break of %d %s, it came back %s",
		afterLong:     "%s: after each of the last %d times the night was long",
		yesterdayLong: "yesterday there was %s, and the night after it was long", yesterdayShort: "yesterday there was %s, but the night after it was short",
		streak: "short nights in a row: %d", afterShort: "before last night there were %d short ones in a row, this one at last is not short",
		secondShort: "the second very short night within a week, the previous one was %s",
		shortSince:  "there has been no night this short since %s", longSince: "there has been no night this long since %s", twoLong: "the second long night in a row",
		debt:   "%s the night was very short, and there has been no long one since",
		better: "yesterday's advice was an early night, but the bedtime is not known; this night was clearly longer than the one before", worse: "yesterday's advice was an early night, but the bedtime is not known; the night was short",
		again:      "yesterday's advice was an early night, but the bedtime is not known; this night was short as well",
		activeLong: "yesterday was a very active day, and the night after it was long", activeShort: "yesterday was a very active day, but the night after it was short",
		pulseHigh: "%s: the pulse was much higher than usual", pulseLow: "%s: the pulse was much lower than usual",
		felt:     "felt yesterday: %s, today: %s",
		weekdays: [7]string{"on Sunday", "on Monday", "on Tuesday", "on Wednesday", "on Thursday", "on Friday", "on Saturday"},
		months:   [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		date:     "%d %s",
	},
	"sr": {
		weekly: "%s %s nedelju zaredom, opet %s", ordinals: []string{"drugu", "treću", "četvrtu", "petu", "šestu", "sedmu"},
		weeklyLong: "%s iz nedelje u nedelju, opet %s", back: "%s: pre toga je bila pauza od %d %s, ponovo je tu %s",
		afterLong:     "%s: posle svakog od poslednjih %d puta noć je bila duga",
		yesterdayLong: "juče je na redu bio %s, a noć posle toga je bila duga", yesterdayShort: "juče je na redu bio %s, a noć posle toga je bila kratka",
		streak: "kratkih noći zaredom: %d", afterShort: "pre prošle noći bilo je %d kratkih zaredom, ova konačno nije kratka",
		secondShort: "druga vrlo kratka noć za nedelju dana, prethodna je bila %s",
		shortSince:  "ovako kratke noći nije bilo od %s", longSince: "ovako duge noći nije bilo od %s", twoLong: "druga duga noć zaredom",
		debt:   "%s je noć bila vrlo kratka, a duge od tada nije bilo",
		better: "jučerašnji savet je bio ranije u krevet, a kada je to bilo, ne zna se; ova noć je bila primetno duža od prethodne", worse: "jučerašnji savet je bio ranije u krevet, a kada je to bilo, ne zna se; noć je bila kratka",
		again:      "jučerašnji savet je bio ranije u krevet, a kada je to bilo, ne zna se; i ova noć je bila kratka",
		activeLong: "juče je bio vrlo aktivan dan, a noć posle njega duga", activeShort: "juče je bio vrlo aktivan dan, a noć posle njega kratka",
		pulseHigh: "%s: puls je bio mnogo viši nego obično", pulseLow: "%s: puls je bio mnogo niži nego obično",
		felt:     "osećaj juče: %s, danas: %s",
		weekdays: [7]string{"u nedelju", "u ponedeljak", "u utorak", "u sredu", "u četvrtak", "u petak", "u subotu"},
		months:   [12]string{"januara", "februara", "marta", "aprila", "maja", "juna", "jula", "avgusta", "septembra", "oktobra", "novembra", "decembra"},
		date:     "%d. %s",
	},
}

// storyLine is one link with the days before; about says what it tells of.
type storyLine struct{ about, text string }

const (
	aboutSport  = "sport" // a workout of today
	aboutNight  = "night" // the night among the nights before
	aboutAfter  = "after" // yesterday and the night after it
	aboutFelt   = "felt"
	aboutAdvice = "advice" // the night after advice to go to bed early: for the card alone
	aboutStress = "stress" // the pulse at rest during the day: for the card alone
	aboutHabit  = "habit"  // nights after a sport: of the coming night, not the last one
)

// weekShift is the importance from which a shift of the week is worth telling.
const weekShift = 1.0

// weekLines tell how the last seven days differ from the seven before them:
// more, less.
var weekLines = map[string]map[string][2]string{
	"ru": {
		"sleep":    {"ночи последней недели в среднем длиннее, чем неделей раньше", "ночи последней недели в среднем короче, чем неделей раньше"},
		"steps":    {"за последнюю неделю ходьбы в среднем больше, чем неделей раньше", "за последнюю неделю ходьбы в среднем меньше, чем неделей раньше"},
		"energy":   {"всю последнюю неделю сил в это время в среднем больше, чем неделей раньше", "всю последнюю неделю сил в это время в среднем меньше, чем неделей раньше"},
		"night_hr": {"пульс во сне последнюю неделю в среднем выше, чем неделей раньше", "пульс во сне последнюю неделю в среднем ниже, чем неделей раньше"},
	},
	"en": {
		"sleep":    {"the nights of the last week were longer on average than a week earlier", "the nights of the last week were shorter on average than a week earlier"},
		"steps":    {"more walking on average over the last week than a week earlier", "less walking on average over the last week than a week earlier"},
		"energy":   {"more energy at this time on average over the last week than a week earlier", "less energy at this time on average over the last week than a week earlier"},
		"night_hr": {"the pulse in sleep was higher on average over the last week than a week earlier", "the pulse in sleep was lower on average over the last week than a week earlier"},
	},
	"sr": {
		"sleep":    {"noći poslednje nedelje su u proseku duže nego nedelju dana ranije", "noći poslednje nedelje su u proseku kraće nego nedelju dana ranije"},
		"steps":    {"poslednje nedelje je u proseku više hodanja nego nedelju dana ranije", "poslednje nedelje je u proseku manje hodanja nego nedelju dana ranije"},
		"energy":   {"poslednje nedelje je u ovo doba u proseku više energije nego nedelju dana ranije", "poslednje nedelje je u ovo doba u proseku manje energije nego nedelju dana ranije"},
		"night_hr": {"puls u snu je poslednje nedelje u proseku viši nego nedelju dana ranije", "puls u snu je poslednje nedelje u proseku niži nego nedelju dana ranije"},
	},
}

// stressLines tell of daytime stress: when it was, and that it is over.
var stressLines = map[string]struct {
	line, much, settled            string
	morning, midday, late, evening string
}{
	"ru": {"стресс сегодня выше обычного: %s пульс в покое был %sвыше, чем всегда", "намного ", ", потом он успокоился", "утром", "в середине дня", "во второй половине дня", "вечером"},
	"en": {"stress today is above the usual: %s the pulse at rest was %shigher than usual", "much ", ", then it settled", "in the morning", "in the middle of the day", "in the afternoon", "in the evening"},
	"sr": {"stres je danas iznad uobičajenog: %s je puls u miru bio %sviši nego inače", "mnogo ", ", a zatim se smirio", "ujutru", "sredinom dana", "posle podne", "uveče"},
}

func stressStory(st Stress, lang string) string {
	w := stressLines[lang]
	when := w.evening
	switch {
	case st.Hour < 11:
		when = w.morning
	case st.Hour < 14:
		when = w.midday
	case st.Hour < 18:
		when = w.late
	}
	much := ""
	if st.Strong {
		much = w.much
	}
	out := fmt.Sprintf(w.line, when, much)
	if st.Settled {
		out += w.settled
	}
	return out
}

// quietStory is the one thing an ordinary day without links of its own can tell of:
// a shift of the week or how the last night compares with the nights before it. A
// shift lasts for days, so the subjects take turns by the date. Walking and energy
// move by the hour, so they are told only of a finished day that has no other line:
// the subject of a card must not change with every sync. In the daytime the night is
// told already, so the day itself is the subject.
func (l *languageWords) quietStory(m Material, lang string) []string {
	day, err := time.Parse("2006-01-02", m.Date)
	if err != nil {
		return nil
	}
	var today []string
	if m.Daytime {
		today = l.ordinaryDay(m, lang)
	}
	week := func(metric string) []string {
		i := slices.IndexFunc(m.Facts, func(f Fact) bool { return f.Metric == metric })
		if i < 0 {
			return nil
		}
		f := m.Facts[i]
		if f.WeekImportance < weekShift || f.Week == nil || f.WeekBefore == nil {
			return nil
		}
		// "Lower this week" beside a night well above the usual only confuses.
		switch side := l.item(f, lang).Side; {
		case *f.Week > *f.WeekBefore && side >= 0:
			return []string{weekLines[lang][metric][0]}
		case *f.Week < *f.WeekBefore && side <= 0:
			return []string{weekLines[lang][metric][1]}
		}
		return nil
	}
	night := func() []string {
		i := slices.IndexFunc(m.Facts, func(f Fact) bool { return f.Metric == "sleep" })
		if i < 0 || m.NightPartial {
			return nil
		}
		return usualNight(m.Story.Nights, m.Facts[i].Usual, noteLines[lang])
	}
	subjects := [][]string{week("sleep"), night(), week("night_hr")}
	for i := range subjects {
		if line := subjects[(day.YearDay()+i)%len(subjects)]; len(line) > 0 {
			return line
		}
	}
	if m.Daytime {
		if m.Hour >= eveningHour {
			today = append(today, week("steps")...)
		}
		return today
	}
	if m.Hour >= finishedHour {
		if line := week("steps"); line != nil {
			return line
		}
		return week("energy")
	}
	return nil
}

func storyTexts(lines []storyLine, limit int, about ...string) []string {
	var out []string
	for _, line := range lines {
		if len(out) < limit && (len(about) == 0 || slices.Contains(about, line.about)) {
			out = append(out, line.text)
		}
	}
	return out
}

// story finds what connects the day with the days before it, the strongest first.
func (l *languageWords) story(m Material, lang string, name func(string) string) []storyLine {
	w, ok := stories[lang]
	today, err := time.Parse("2006-01-02", m.Date)
	if !ok || err != nil {
		return nil
	}
	var out []storyLine
	about := aboutSport
	add := func(format string, args ...any) { out = append(out, storyLine{about, fmt.Sprintf(format, args...)}) }
	back := func(ago int) time.Time { return today.AddDate(0, 0, -ago) }
	on := func(ago int) string { return w.on(back(ago)) }

	// Today shows the mark of stress beside the card, so the two must agree.
	if m.Stress != nil {
		about = aboutStress
		add("%s", stressStory(*m.Stress, lang))
		about = aboutSport
	}

	usual := 0.0
	for _, f := range m.Facts {
		if f.Metric == "sleep" {
			usual = f.Usual
		}
	}
	nights := m.Story.Nights
	known := func(ago int) bool { _, ok := nights[ago]; return ok && usual > 0 }
	short := func(ago int) bool { return known(ago) && nights[ago] <= usual-nightApart }
	long := func(ago int) bool { return known(ago) && nights[ago] >= usual+nightApart/2 }
	streak := func(from int) (n int) {
		for short(from + n) {
			n++
		}
		return n
	}

	// The days ago of each earlier time of a sport, one per day, walks left out.
	times := map[string][]int{}
	for _, p := range m.Story.Workouts {
		if d := times[p.Name]; p.Name != "Walking" && (len(d) == 0 || d[len(d)-1] != p.DaysAgo) {
			times[p.Name] = append(d, p.DaysAgo)
		}
	}
	for _, t := range m.Workouts {
		label, before := strings.ToLower(name(t.Name)), times[t.Name]
		for _, line := range l.habit(w, today, label, before, lang, l.today) {
			add("%s", line)
		}
		if last := before[:min(len(before), 3)]; len(last) >= 2 && !slices.ContainsFunc(last, func(d int) bool { return d < 2 || !long(d-1) }) {
			about = aboutHabit
			add(w.afterLong, label, len(last))
			about = aboutSport
		}
		if t.HR != nil && t.UsualHR != nil {
			switch diff := *t.HR - *t.UsualHR; {
			case diff >= unusualPulse:
				add(w.pulseHigh, label)
			case diff <= -unusualPulse:
				add(w.pulseLow, label)
			}
		}
	}

	about = aboutNight
	if !m.NightPartial && known(0) {
		// Days to the last night at least as short (long). With more than one night
		// in ten unknown on the way nobody can say there was none.
		since, unknown := 0, 0
		for d := 1; d <= 60 && since == 0; d++ {
			if !known(d) {
				unknown++
			} else if short(0) && nights[d] <= nights[0] || long(0) && nights[d] >= nights[0] {
				since = d
			}
		}
		if nights[0] <= usual-veryShort {
			var earlier []int
			for d := 1; d < 7; d++ {
				if known(d) && nights[d] <= usual-veryShort {
					earlier = append(earlier, d)
				}
			}
			if len(earlier) == 1 && earlier[0] > 1 { // the one of yesterday is told by the streak
				add(w.secondShort, w.weekdays[back(earlier[0]).Weekday()])
			}
		}
		if since >= sinceDays && unknown*10 <= since {
			add(map[bool]string{true: w.shortSince, false: w.longSince}[short(0)], on(since))
		}
		if n := streak(0); n > 1 {
			add(w.streak, n)
		} else if n := streak(1); n > 1 {
			add(w.afterShort, n)
		} else if long(0) && long(1) && !long(2) {
			add("%s", w.twoLong)
		}
		for d := 1; d < 5 && slices.Contains([]string{"bed", "catch_up"}, m.Decision.Kind) && known(d-1) && !long(d-1); d++ {
			if known(d) && nights[d] <= usual-veryShort {
				add(w.debt, w.weekdays[back(d).Weekday()])
				break
			}
		}
		about = aboutAfter
		sport := ""
		for _, p := range m.Story.Workouts {
			if p.DaysAgo == 1 && p.Name != "Walking" {
				sport = strings.ToLower(name(p.Name))
			}
		}
		switch {
		case sleepAdvice[m.Story.Yesterday] && short(0) && short(1):
			about = aboutAdvice
			add("%s", w.again)
		case sleepAdvice[m.Story.Yesterday] && short(0):
			about = aboutAdvice
			add("%s", w.worse)
		case sleepAdvice[m.Story.Yesterday] && known(1) && nights[0]-nights[1] >= nightApart:
			about = aboutAdvice
			add("%s", w.better)
		case sport != "" && long(0):
			add(w.yesterdayLong, sport)
		case sport != "" && short(0):
			add(w.yesterdayShort, sport)
		case activeDay[m.Story.Yesterday] && long(0):
			add("%s", w.activeLong)
		case activeDay[m.Story.Yesterday] && short(0):
			add("%s", w.activeShort)
		}
	}

	about = aboutFelt
	felt := map[int]string{}
	for _, a := range m.Answers {
		felt[a.DaysAgo] = a.Answer
	}
	poor := func(a string) bool { return a == "meh" || a == "sick" }
	if felt[0] != "" && felt[1] != "" && poor(felt[0]) != poor(felt[1]) {
		add(w.felt, l.felt[felt[1]], l.felt[felt[0]])
	}
	return out
}

func (w storyWords) on(day time.Time) string {
	return fmt.Sprintf(w.date, day.Day(), w.months[day.Month()-1])
}

// habit tells of a sport that comes back week after week or after a long break;
// before holds the days ago of its earlier times, the newest
// first, when names the day itself.
func (l *languageWords) habit(w storyWords, day time.Time, label string, before []int, lang, when string) []string {
	var out []string
	weeks := 1
	for slices.Contains(before, 7*weeks) {
		weeks++
	}
	switch on := w.weekdays[day.Weekday()]; {
	case weeks > len(w.ordinals)+1:
		out = append(out, fmt.Sprintf(w.weeklyLong, label, on))
	case weeks > 1:
		out = append(out, fmt.Sprintf(w.weekly, label, w.ordinals[weeks-2], on))
	}
	if weeks > 2 {
		return out // a break before a run this long is old news
	}
	// The break may have ended on this day or with this run of weeks.
	started := 7 * (weeks - 1)
	if i := slices.IndexFunc(before, func(d int) bool { return d > started }); i >= 0 && before[i]-started >= longBreak {
		gap := (before[i] - started) / 7
		if started > 0 {
			when = w.on(day.AddDate(0, 0, -started))
		}
		out = append(out, fmt.Sprintf(w.back, label, gap, l.weeks[plural(gap, lang)], when))
	}
	return out
}
