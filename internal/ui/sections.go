package ui

import (
	"context"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// chartPresentationID names the catalog entry that styles a chart: the metric
// itself, readiness for the virtual readiness series and the sleep stages
// entry for the stacked sleep chart (all stages share the sleep token).
func chartPresentationID(c SectionChart) string {
	switch {
	case c.Metric != "":
		return c.Metric
	case c.Virtual:
		return "readiness"
	case c.Stacked:
		return "sleep_deep"
	}
	return ""
}

// SectionChart describes a chart to render on a section page.
//
// Color is the light-theme hex (#rrggbb); ColorDark is the dark-theme
// counterpart. Native clients (health-sync iOS) pick by current color
// scheme; the web dashboard reads Color only and lets CSS handle theme
// switches separately. Keep both fields in lockstep — every entry that
// sets Color must also set ColorDark, otherwise iOS renders chart lines
// in dsAccent on dark mode (parseColor fallback). Picking conventions:
// Tailwind 500/600 for light, 400 family for dark (better contrast on
// dark cards while staying recognisably the same hue).
type SectionChart struct {
	ID        string
	Metric    string
	Agg       string
	Label     string
	Unit      string
	Color     string
	ColorDark string
	// ColorToken is the design-system domain colour (heart, cardio, activity,
	// sleep, readiness; warn/good/danger are reserved for status). It is filled
	// from the metric presentation catalog when the page is built, so sectionMeta
	// carries no colour tokens. Hex Color/ColorDark stay as fallbacks.
	ColorToken string
	Type       string // "line" or "bar"
	Stacked    bool
	Virtual    bool
}

// SectionExplain is a "How it works" card.
type SectionExplain struct {
	Title string
	Body  string
}

// SectionDetail is a single metric detail row.
type SectionDetail struct {
	Label string
	Value string
	Trend string // "positive", "negative", "stable"
	Note  string
	AsOf  string // YYYY-MM-DD of the measured value
}

// SectionPageData is the payload behind /api/section/{key}.
type SectionPageData struct {
	SectionKey   string
	SectionTitle string
	Summary      string
	Details      []SectionDetail
	Charts       []SectionChart
	Explains     []SectionExplain
}

// sectionMeta defines the charts and explainer keys for each section.
var sectionMeta = map[string]struct {
	Charts      []SectionChart
	ExplainKeys []string
}{
	"recovery": {
		Charts: []SectionChart{
			{ID: "sc-hrv", Metric: "heart_rate_variability", Agg: "AVG", Label: "HRV", Unit: "ms", Color: "#e11d48", ColorDark: "#fb7185", Type: "line"},
			{ID: "sc-rhr", Metric: "resting_heart_rate", Agg: "AVG", Label: "Resting HR", Unit: "bpm", Color: "#f97316", ColorDark: "#fb923c", Type: "line"},
			{ID: "sc-ready", Virtual: true, Label: "Recovery", Unit: "", Color: "#0ea5e9", ColorDark: "#38bdf8", Type: "line"},
		},
		ExplainKeys: []string{"explain_hrv", "explain_rhr", "explain_readiness_score"},
	},
	"sleep": {
		Charts: []SectionChart{
			{ID: "sc-sleep", Stacked: true, Label: "Sleep Phases", Unit: "h"},
		},
		ExplainKeys: []string{"explain_sleep_deep", "explain_sleep_rem", "explain_sleep_reg"},
	},
	"activity": {
		Charts: []SectionChart{
			{ID: "sc-steps", Metric: "step_count", Agg: "SUM", Label: "Steps", Unit: "", Color: "#059669", ColorDark: "#34d399", Type: "bar"},
			{ID: "sc-cal", Metric: "active_energy", Agg: "SUM", Label: "Active Energy", Unit: "kcal", Color: "#d97706", ColorDark: "#fbbf24", Type: "bar"},
			{ID: "sc-ex", Metric: "apple_exercise_time", Agg: "SUM", Label: "Exercise", Unit: "min", Color: "#2563eb", ColorDark: "#60a5fa", Type: "bar"},
		},
		ExplainKeys: []string{"explain_steps", "explain_exercise"},
	},
	"cardio": {
		Charts: []SectionChart{
			{ID: "sc-spo2", Metric: "blood_oxygen_saturation", Agg: "AVG", Label: "SpO₂", Unit: "%", Color: "#06b6d4", ColorDark: "#22d3ee", Type: "line"},
			{ID: "sc-vo2", Metric: "vo2_max", Agg: "AVG", Label: "VO₂ Max", Unit: "ml/kg/min", Color: "#8b5cf6", ColorDark: "#a78bfa", Type: "line"},
			{ID: "sc-resp", Metric: "respiratory_rate", Agg: "AVG", Label: "Respiratory Rate", Unit: "br/min", Color: "#0ea5e9", ColorDark: "#38bdf8", Type: "line"},
		},
		ExplainKeys: []string{"explain_spo2", "explain_vo2", "explain_resp"},
	},
}

// sectionExplains holds all "How it works" texts keyed by language and explain key.
var sectionExplains = map[string]map[string]SectionExplain{
	"en": {
		"explain_hrv":             {Title: "Heart Rate Variability (HRV)", Body: "HRV shows how much the intervals between heartbeats differ. When it is above your usual level, you have usually recovered well. The recovery score reads it in sleep and compares it with your own nights of the last month."},
		"explain_rhr":             {Title: "Resting Heart Rate", Body: "RHR reflects cardiovascular efficiency. A lower-than-usual RHR suggests solid recovery; an elevated RHR often signals stress, illness, or incomplete recovery. Five-day trends are more meaningful than a single reading."},
		"explain_readiness_score": {Title: "Recovery Score", Body: "Made of HRV in sleep (40%), sleep (35%) and heart rate in sleep (25%). Each part compares last night and the recent nights with your usual level. 70 is an ordinary day, above 80 is really good."},
		"explain_sleep_deep":      {Title: "Deep (Slow-Wave) Sleep", Body: "The most physically restorative phase — growth hormone is released, muscles repair, and immune function strengthens. Aim for ≥15% of total sleep. Deep sleep occurs mainly in the first half of the night."},
		"explain_sleep_rem":       {Title: "REM Sleep", Body: "REM supports memory consolidation and emotional regulation. Healthy adults spend ~20–25% of sleep in REM. Alcohol and sleep deprivation suppress REM disproportionately."},
		"explain_sleep_reg":       {Title: "Sleep Regularity", Body: "Consistent sleep and wake times predict health outcomes independently of duration. The ±Xh value shows your standard deviation in nightly sleep length."},
		"explain_steps":           {Title: "Usual Steps", Body: "Usual steps are the median of your last 28 days, not a fixed 10,000. If you are close to it, your activity is steady."},
		"explain_exercise":        {Title: "Exercise Time", Body: "WHO recommends 150–300 min/week of moderate aerobic activity (~30 min/day). Apple Exercise ring counts active minutes above brisk-walk intensity."},
		"explain_spo2":            {Title: "Blood Oxygen (SpO₂)", Body: "Normal resting SpO₂ is 95–100%. Below 92% indicates reduced respiratory reserve. Consumer wearables may overestimate by 2–3%."},
		"explain_vo2":             {Title: "VO₂ Max", Body: "The gold standard for cardiorespiratory fitness. Each 1-MET improvement reduces all-cause mortality risk by ~13%. Track your personal trend rather than the absolute number."},
		"explain_resp":            {Title: "Respiratory Rate", Body: "Normal adult resting rate is 12–20 br/min. Persistent elevation (>20) may signal respiratory illness, autonomic stress, or overtraining."},
	},
	"ru": {
		"explain_hrv":             {Title: "Вариабельность пульса (ВСР)", Body: "Вариабельность пульса (ВСР) показывает, насколько по-разному идут промежутки между ударами сердца. Обычно чем она выше твоего привычного уровня, тем лучше ты восстановился. Сравниваем с твоими значениями за последние 30 дней."},
		"explain_rhr":             {Title: "Пульс в покое", Body: "Пульс в покое показывает, как легко работает сердце. Пульс ниже обычного говорит о хорошем восстановлении, а повышенный часто бывает при стрессе или начале болезни."},
		"explain_readiness_score": {Title: "Оценка восстановления", Body: "Складывается из ВСР во сне (40%), сна (35%) и пульса во сне (25%). Каждая часть сравнивает последнюю ночь и недавние ночи с твоим обычным уровнем. 70 — обычный день, выше 80 — действительно хорошо."},
		"explain_sleep_deep":      {Title: "Глубокий сон", Body: "Самая восстановительная фаза — выделяется гормон роста, мышцы восстанавливаются, укрепляется иммунитет. Цель: ≥15% общего сна. Глубокий сон преобладает в первой половине ночи."},
		"explain_sleep_rem":       {Title: "Быстрый сон (REM)", Body: "Быстрый сон помогает закреплять память и справляться с эмоциями. Обычно это около 20–25% сна. Алкоголь и недосып сильно его сокращают."},
		"explain_sleep_reg":       {Title: "Регулярность сна", Body: "Постоянное время отхода ко сну и пробуждения важно для здоровья не меньше, чем длительность сна. Значение ±X ч показывает, насколько сильно обычно меняется длина твоего сна."},
		"explain_steps":           {Title: "Обычные шаги", Body: "Обычное число шагов — медиана твоих последних 28 дней, а не фиксированные 10 000. Если ты близко к нему, активность стабильная."},
		"explain_exercise":        {Title: "Время упражнений", Body: "ВОЗ советует 150–300 минут умеренной активности в неделю (около 30 минут в день). Часы считают минуты, когда ты двигаешься интенсивнее быстрой ходьбы."},
		"explain_spo2":            {Title: "Кислород в крови", Body: "В покое норма — 95–100%. Ниже 92% говорит о том, что дыхательный запас снижен. Часы могут завышать значение на 2–3%."},
		"explain_vo2":             {Title: "Аэробная форма (VO2 max)", Body: "Главный показатель выносливости сердца и лёгких. Даже небольшой рост заметно снижает риски для здоровья. Следи за своей динамикой, а не за самим числом."},
		"explain_resp":            {Title: "Частота дыхания", Body: "В покое норма — 12–20 вдохов в минуту. Если долго держится выше 20, это бывает при простуде или перетренированности."},
	},
	"sr": {
		"explain_hrv":             {Title: "Varijabilnost pulsa (HRV)", Body: "Varijabilnost pulsa (HRV) pokazuje koliko se razlikuju razmaci između otkucaja srca. Kada je viša od tvog uobičajenog nivoa, obično si se dobro oporavio."},
		"explain_rhr":             {Title: "Puls u miru", Body: "Puls u miru odražava efikasnost kardiovaskularnog sistema. Niži puls ukazuje na dobar oporavak; povišeni puls često signalizira stres ili bolest."},
		"explain_readiness_score": {Title: "Ocena oporavka", Body: "Sastoji se od HRV u snu (40%), sna (35%) i pulsa u snu (25%). Svaki deo poredi poslednju noć i nedavne noći sa tvojim uobičajenim nivoom."},
		"explain_sleep_deep":      {Title: "Duboki san", Body: "Najrestorativnija faza — oslobađa se hormon rasta, mišići se oporavljaju. Cilj: ≥15% ukupnog sna."},
		"explain_sleep_rem":       {Title: "REM san", Body: "REM podržava konsolidaciju memorije i emocionalnu regulaciju. Zdravi odrasli provode ~20–25% sna u REM fazi."},
		"explain_sleep_reg":       {Title: "Regularnost sna", Body: "Konzistentno vreme spavanja i buđenja predviđa zdravstvene ishode nezavisno od trajanja."},
		"explain_steps":           {Title: "Uobičajeni koraci", Body: "Uobičajen broj koraka je medijana tvojih poslednjih 28 dana, a ne fiksnih 10.000."},
		"explain_exercise":        {Title: "Vreme vežbanja", Body: "WHO preporučuje 150–300 min/nedelje umerene aerobne aktivnosti (~30 min/dan)."},
		"explain_spo2":            {Title: "Kiseonik u krvi (SpO₂)", Body: "Normalan SpO₂ u miru je 95–100%. Ispod 92% ukazuje na smanjenu respiratornu rezervu."},
		"explain_vo2":             {Title: "VO₂ Maks", Body: "Zlatni standard kardiorespiratornog fitnesa. Svako poboljšanje od 1 MET smanjuje rizik od sveukupne smrtnosti za ~13%."},
		"explain_resp":            {Title: "Respiratorni ritam", Body: "Normalna frekvencija disanja u miru je 12–20 ud/min. Trajno povišenje (>20) može signalizirati respiratornu bolest."},
	},
}

// sectionCharts returns a section's charts with labels and colour tokens from
// the presentation catalog.
func sectionCharts(key, lang string) []SectionChart {
	meta := sectionMeta[key]
	charts := make([]SectionChart, len(meta.Charts))
	copy(charts, meta.Charts)
	catalog := dbtmetrics.Presentation()
	for i := range charts {
		if id := chartPresentationID(charts[i]); id != "" {
			if entry, ok := catalog.Resolve(id); ok {
				charts[i].ColorToken = entry.ColorToken
			}
		}
		if charts[i].Metric != "" {
			if v, ok := catalog.ShortName(charts[i].Metric, lang); ok {
				charts[i].Label = v
			}
		}
		if charts[i].Virtual {
			charts[i].Label = T(lang, "trend_readiness")
		}
		if charts[i].Stacked {
			charts[i].Label = T(lang, "sleep_section")
		}
	}
	return charts
}

// buildSectionPage creates a SectionPageData for the given section key. A
// briefing that cannot be read leaves the details and summary empty (the
// released pages and /api/section/{key} behaviour); ReadSectionPage reports it.
func (h *Handler) buildSectionPage(ctx context.Context, key, lang string, db *storage.DB) SectionPageData {
	br, err := db.GetHealthBriefingContext(ctx, lang)
	if err != nil {
		br = nil
	}
	return sectionPageFromBriefing(key, lang, br)
}

// ReadSectionPage is buildSectionPage for server-driven screens: the same
// briefing with the same effects, and a failed briefing read is returned instead of swallowed, so a screen never publishes a section
// whose details silently vanished. A briefing that exists but has no entry for
// the section is not an error: the section simply has no details.
func ReadSectionPage(ctx context.Context, key, lang string, db *storage.DB) (SectionPageData, error) {
	if _, ok := sectionMeta[key]; !ok {
		return SectionPageData{}, fmt.Errorf("unknown section %q", key)
	}
	br, err := db.GetHealthBriefingForScreenContext(ctx, lang)
	if err != nil {
		return SectionPageData{}, fmt.Errorf("section %s: briefing: %w", key, err)
	}
	return sectionPageFromBriefing(key, lang, br), nil
}

// sectionPageFromBriefing assembles the page from the static section metadata
// and the section the briefing carries for key (br may be nil).
func sectionPageFromBriefing(key, lang string, br *health.BriefingResponse) SectionPageData {
	meta := sectionMeta[key]
	charts := sectionCharts(key, lang)

	// i18n section title
	titleKeys := map[string]string{
		"recovery": "recovery",
		"sleep":    "sleep_section",
		"activity": "cat_activity",
		"cardio":   "cat_heart",
	}
	title := T(lang, titleKeys[key])

	// Explainer cards
	var explains []SectionExplain
	langExplains := sectionExplains[lang]
	if langExplains == nil {
		langExplains = sectionExplains["en"]
	}
	for _, ek := range meta.ExplainKeys {
		if ex, ok := langExplains[ek]; ok {
			explains = append(explains, ex)
		}
	}

	// Get section details from briefing
	var summary string
	var details []SectionDetail
	if br != nil {
		for _, s := range br.Sections {
			if s.Key == key {
				summary = s.Summary
				for _, d := range s.Details {
					details = append(details, SectionDetail{
						Label: d.Label,
						Value: d.Value,
						Trend: d.Trend,
						Note:  d.Note,
						AsOf:  d.AsOf,
					})
				}
				break
			}
		}
	}

	return SectionPageData{
		SectionKey:   key,
		SectionTitle: title,
		Summary:      summary,
		Details:      details,
		Charts:       charts,
		Explains:     explains,
	}
}
