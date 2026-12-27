package storage

import (
	"context"
	"fmt"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"strings"
)

// Never forward free-form imported names or identifiers to the provider.
var workoutLabels = map[string][3]string{
	"Elliptical":                       {"Elliptical", "Эллиптический тренажёр", "Eliptični trenažer"},
	"Stair Stepper":                    {"Stair Stepper", "Степпер", "Steper"},
	"Core Training":                    {"Core Training", "Тренировка мышц кора", "Trening trupa"},
	"Flexibility":                      {"Flexibility", "Растяжка", "Istezanje"},
	"Mind and Body":                    {"Mind and Body", "Дыхание и движение", "Um i telo"},
	"Dance":                            {"Dance", "Танцы", "Ples"},
	"American Football":                {"American Football", "Американский футбол", "Američki fudbal"},
	"Baseball":                         {"Baseball", "Бейсбол", "Bejzbol"},
	"Boxing":                           {"Boxing", "Бокс", "Boks"},
	"Kickboxing":                       {"Kickboxing", "Кикбоксинг", "Kik-boks"},
	"Martial Arts":                     {"Martial Arts", "Единоборства", "Borilačke veštine"},
	"Climbing":                         {"Climbing", "Скалолазание", "Penjanje"},
	"Cross Training":                   {"Cross Training", "Кросс-тренинг", "Kros trening"},
	"Mixed Cardio":                     {"Mixed Cardio", "Смешанное кардио", "Mešoviti kardio"},
	"Skating":                          {"Skating", "Катание на коньках", "Klizanje"},
	"Snow Sports":                      {"Snow Sports", "Зимние виды спорта", "Zimski sportovi"},
	"Surfing":                          {"Surfing", "Сёрфинг", "Surfovanje"},
	"Water Sports":                     {"Water Sports", "Водные виды спорта", "Sportovi na vodi"},
	"Play":                             {"Play", "Подвижные игры", "Igra"},
	"Downhill Skiing":                  {"Downhill Skiing", "Горные лыжи", "Alpsko skijanje"},
	"Equestrian Sports":                {"Equestrian Sports", "Конный спорт", "Konjički sport"},
	"Underwater Diving":                {"Underwater Diving", "Дайвинг", "Ronjenje"},
	"Tennis":                           {"Tennis", "Теннис", "Tenis"},
	"Indoor Run":                       {"Indoor run", "Бег в помещении", "Trčanje unutra"},
	"Outdoor Run":                      {"Outdoor run", "Бег на улице", "Trčanje napolju"},
	"Walking":                          {"Walking", "Ходьба", "Hodanje"},
	"Hiking":                           {"Hiking", "Поход", "Planinarenje"},
	"Indoor Cycling":                   {"Indoor cycling", "Велотренажёр", "Sobni bicikl"},
	"Outdoor Cycling":                  {"Outdoor cycling", "Велопрогулка", "Vožnja bicikla"},
	"Swimming":                         {"Swimming", "Плавание", "Plivanje"},
	"Rowing":                           {"Rowing", "Гребля", "Veslanje"},
	"Yoga":                             {"Yoga", "Йога", "Joga"},
	"Pilates":                          {"Pilates", "Пилатес", "Pilates"},
	"Traditional Strength Training":    {"Strength training", "Силовая тренировка", "Trening snage"},
	"Functional Strength Training":     {"Functional strength training", "Функциональная тренировка", "Funkcionalni trening"},
	"High Intensity Interval Training": {"Interval training", "Интервальная тренировка", "Intervalni trening"},
	"HIIT":                             {"Interval training", "Интервальная тренировка", "Intervalni trening"},
	"Soccer":                           {"Soccer", "Футбол", "Fudbal"},
	"Basketball":                       {"Basketball", "Баскетбол", "Košarka"},
	// The rest of the HealthKit types; the names are those of the Apple Health export.
	"Archery":                         {"Archery", "Стрельба из лука", "Streličarstvo"},
	"Australian Football":             {"Australian Football", "Австралийский футбол", "Australijski fudbal"},
	"Badminton":                       {"Badminton", "Бадминтон", "Badminton"},
	"Barre":                           {"Barre", "Барре", "Barre"},
	"Bowling":                         {"Bowling", "Боулинг", "Kuglanje"},
	"Cooldown":                        {"Cooldown", "Заминка", "Hlađenje"},
	"Cricket":                         {"Cricket", "Крикет", "Kriket"},
	"Cross Country Skiing":            {"Cross Country Skiing", "Беговые лыжи", "Skijaško trčanje"},
	"Curling":                         {"Curling", "Кёрлинг", "Karling"},
	"Disc Sports":                     {"Disc Sports", "Фрисби", "Frizbi"},
	"Fencing":                         {"Fencing", "Фехтование", "Mačevanje"},
	"Fishing":                         {"Fishing", "Рыбалка", "Pecanje"},
	"Fitness Gaming":                  {"Fitness Gaming", "Фитнес-игры", "Fitnes igre"},
	"Golf":                            {"Golf", "Гольф", "Golf"},
	"Gymnastics":                      {"Gymnastics", "Гимнастика", "Gimnastika"},
	"Hand Cycling":                    {"Hand Cycling", "Ручной велосипед", "Ručni bicikl"},
	"Handball":                        {"Handball", "Гандбол", "Rukomet"},
	"Hockey":                          {"Hockey", "Хоккей", "Hokej"},
	"Hunting":                         {"Hunting", "Охота", "Lov"},
	"Jump Rope":                       {"Jump Rope", "Скакалка", "Preskakanje vijače"},
	"Lacrosse":                        {"Lacrosse", "Лакросс", "Lakros"},
	"Paddle Sports":                   {"Paddle Sports", "Гребля на байдарке или сапе", "Veslanje na kajaku ili dasci"},
	"Pickleball":                      {"Pickleball", "Пиклбол", "Piklbol"},
	"Preparation And Recovery":        {"Preparation and Recovery", "Разминка и восстановление", "Priprema i oporavak"},
	"Racquetball":                     {"Racquetball", "Ракетбол", "Reketbol"},
	"Rugby":                           {"Rugby", "Регби", "Ragbi"},
	"Sailing":                         {"Sailing", "Парусный спорт", "Jedrenje"},
	"Snowboarding":                    {"Snowboarding", "Сноуборд", "Snoubord"},
	"Softball":                        {"Softball", "Софтбол", "Softbol"},
	"Squash":                          {"Squash", "Сквош", "Skvoš"},
	"Swim Bike Run":                   {"Swim Bike Run", "Триатлон", "Triatlon"},
	"Table Tennis":                    {"Table Tennis", "Настольный теннис", "Stoni tenis"},
	"Tai Chi":                         {"Tai Chi", "Тай-чи", "Tai či"},
	"Track And Field":                 {"Track and Field", "Лёгкая атлетика", "Atletika"},
	"Transition":                      {"Transition", "Переход между видами", "Prelaz između disciplina"},
	"Volleyball":                      {"Volleyball", "Волейбол", "Odbojka"},
	"Water Fitness":                   {"Water Fitness", "Аквафитнес", "Akva fitnes"},
	"Water Polo":                      {"Water Polo", "Водное поло", "Vaterpolo"},
	"Wheelchair Run Pace":             {"Wheelchair Run Pace", "Быстрая езда на коляске", "Brza vožnja kolicima"},
	"Wheelchair Walk Pace":            {"Wheelchair Walk Pace", "Прогулка на коляске", "Šetnja kolicima"},
	"Wrestling":                       {"Wrestling", "Борьба", "Rvanje"},
	"Mind And Body":                   {"Mind and Body", "Дыхание и движение", "Um i telo"},
	"Skating Sports":                  {"Skating", "Катание на коньках", "Klizanje"},
	"Surfing Sports":                  {"Surfing", "Сёрфинг", "Surfovanje"},
	"Stair Climbing":                  {"Stair Stepper", "Степпер", "Steper"},
	"Stairs":                          {"Stair Stepper", "Степпер", "Steper"},
	"Step Training":                   {"Stair Stepper", "Степпер", "Steper"},
	"Social Dance":                    {"Dance", "Танцы", "Ples"},
	"Cardio Dance":                    {"Dance", "Танцы", "Ples"},
	"Dance Inspired Training":         {"Dance", "Танцы", "Ples"},
	"Mixed Metabolic Cardio Training": {"Mixed Cardio", "Смешанное кардио", "Mešoviti kardio"},
}

func knownWorkout(name string) bool { _, ok := workoutLabels[name]; return ok }

func (s *DB) recentWorkout(ctx context.Context, date, lang string, now time.Time) (*health.DailyInsightNarrativeFact, error) {
	fact, _, err := s.latestSession(ctx, date, lang, now)
	return fact, err
}
func (s *DB) latestSession(ctx context.Context, date, lang string, now time.Time) (*health.DailyInsightNarrativeFact, *health.WorkoutLink, error) {
	rows, err := s.sessions(ctx, date, lang, now, 3, 1)
	if err != nil || len(rows) == 0 {
		return nil, nil, err
	}
	w := rows[0]
	return &w.fact, &health.WorkoutLink{ID: w.card.ID, Date: w.card.Date, Label: w.when + " · " + w.card.Sport + " · " + w.card.Duration}, nil
}

type session struct {
	comparison string
	card       health.WorkoutCard
	fact       health.DailyInsightNarrativeFact
	when       string
	recent     bool

	name      string // the stored type, "" when it is not known
	daysAgo   int
	minutes   float64
	pulse, km *float64

	peak, kcal *float64
}

func (s *DB) sessions(ctx context.Context, date, lang string, now time.Time, window, limit int) ([]session, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	relation := s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1")
	sql := dbtmetrics.WorkoutContextSQL(relation)
	rows, err := s.pool.Query(ctx, sql, date, now, s.reportTZLocationContext(ctx).String(), window, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []session
	for rows.Next() {
		var name string
		var days, n, minutes, samples int
		var delta [4]*int
		var pulse, previous, peak, kcal, change *int
		var km *float64
		var zones []int32
		var recent bool
		c := health.WorkoutCard{Metrics: []health.WorkoutMetric{}}
		if err := rows.Scan(&name, &days, &n, &minutes, &pulse, &previous, &c.ID, &c.Date, &c.Time, &peak, &kcal, &km, &zones, &recent, &change, &samples, &delta[0], &delta[1], &delta[2], &delta[3]); err != nil {
			return nil, err
		}
		i := map[string]int{"ru": 1, "sr": 2}[lang]
		label, known := workoutLabels[name]
		if !known {
			label = [3]string{"Workout", "Тренировка", "Trening"}
		}
		when := c.Date
		if days >= 0 && days < 3 {
			when = [3][3]string{{"Today", "Yesterday", "Two days ago"}, {"Сегодня", "Вчера", "Позавчера"}, {"Danas", "Juče", "Prekjuče"}}[i][days]
		}
		unit := [3]string{" min", " мин", " min"}[i]
		duration := fmt.Sprint(minutes) + unit
		text := when + " · " + label[i] + " · " + duration
		values := []string{duration}
		if pulse != nil {
			hr := fmt.Sprint(*pulse) + [3]string{" bpm", " уд/мин", " otk/min"}[i]
			text += [3]string{", average heart rate ", ", средний пульс ", ", prosečan puls "}[i] + hr
			values = append(values, hr)
		}
		if known && previous != nil {
			mean := fmt.Sprint(*previous) + unit
			// The usual is taken from three to five sessions (workout_usual_v1).
			n := samples - 3
			c.Comparison = [3][3]string{
				{"Average of the previous three sessions: ", "Average of the previous four sessions: ", "Average of the previous five sessions: "},
				{"Средняя длительность трёх предыдущих тренировок: ", "Средняя длительность четырёх предыдущих тренировок: ", "Средняя длительность пяти предыдущих тренировок: "},
				{"Prosek prethodna tri treninga: ", "Prosek prethodna četiri treninga: ", "Prosek prethodnih pet treninga: "},
			}[i][n] + mean
			text += [3][3]string{
				{". Average duration of the previous three sessions of this type was ", ". Average duration of the previous four sessions of this type was ", ". Average duration of the previous five sessions of this type was "},
				{". Три предыдущие тренировки этого типа длились в среднем ", ". Четыре предыдущие тренировки этого типа длились в среднем ", ". Пять предыдущих тренировок этого типа длились в среднем "},
				{". Prethodna tri treninga ovog tipa trajala su u proseku ", ". Prethodna četiri treninga ovog tipa trajala su u proseku ", ". Prethodnih pet treninga ovog tipa trajalo je u proseku "},
			}[i][n] + mean
			values = append(values, mean)
		}
		c.Sport, c.Duration = label[i], duration
		u := [3]string{" bpm", " уд/мин", " otk/min"}[i]
		add := func(labels [3]string, value string) {
			c.Metrics = append(c.Metrics, health.WorkoutMetric{Label: labels[i], Value: value})
		}
		if pulse != nil {
			add([3]string{"Avg HR", "Средний пульс", "Prosečan puls"}, fmt.Sprint(*pulse)+u)
		}
		if peak != nil && (pulse == nil || *peak >= *pulse) {
			add([3]string{"Peak HR", "Пиковый пульс", "Najviši puls"}, fmt.Sprint(*peak)+u)
		}
		if kcal != nil {
			add([3]string{"Energy", "Энергия", "Energija"}, fmt.Sprint(*kcal)+[3]string{" kcal", " ккал", " kcal"}[i])
		}
		if km != nil && *km > 0 {
			v := fmt.Sprintf("%.2f", *km)
			if i != 0 {
				v = strings.Replace(v, ".", ",", 1)
			}
			add([3]string{"Distance", "Дистанция", "Distanca"}, v+[3]string{" km", " км", " km"}[i])
		}
		for j, z := range zones {
			c.Zones = append(c.Zones, health.WorkoutMetric{Label: [3]string{"Zone ", "Зона ", "Zona "}[i] + fmt.Sprint(j+1), Value: fmt.Sprintf("%d:%02d", z/60, z%60)})
		}
		summary := "Completed today: " + label[i] + "."
		if known && change != nil && *change != 0 {
			word := "Короче"
			if *change > 0 {
				word = "Дольше"
			}
			summary += " " + word + " среднего по " + []string{"трём", "четырём", "пяти"}[samples-3] + " предыдущим тренировкам этого вида."
		}
		fact := health.DailyInsightNarrativeFact{ID: "recent_workout", EditorSummary: summary, Domain: "activity", Meaning: "latest_completed_workout", Window: fmt.Sprintf("days_ago=%d sessions_on_day=%d", days, n), Authority: "recorded", Fresh: true, Statement: text + ".", DisplayValues: values, EvidenceIDs: []string{"recent_workout"}}
		if known {
			fact.StorySport = name
		}
		comparison := ""
		if known && samples > 0 && lang == "ru" {
			if copy := workoutWording(c.Sport, samples, delta); copy != "" {
				fact.EditorSummary = copy
			}
			comparison = ". Сравнение с " + []string{"средним трёх", "средним четырёх", "средним пяти"}[samples-3] + " предыдущих занятий того же вида по округлённым значениям."
			for i, d := range delta {
				if d != nil {
					comparison += " " + []string{"Длительность", "Средний пульс", "Расход энергии в ккал", "Дистанция"}[i] + " " + []string{"меньше", "совпадает", "больше"}[*d+1] + "."
				}
			}
		}
		this := session{comparison: comparison, card: c, fact: fact, when: when, recent: recent, daysAgo: days, minutes: float64(minutes), km: km}
		if known {
			this.name = name
		}
		if pulse != nil {
			hr := float64(*pulse)
			this.pulse = &hr
		}
		if peak != nil {
			hr := float64(*peak)
			this.peak = &hr
		}
		if kcal != nil {
			v := float64(*kcal)
			this.kcal = &v
		}
		result = append(result, this)
	}
	return result, rows.Err()
}

// Keep the reference group and direction supplied by dbt. No conclusions
// about effort or fitness are implied by the pulse comparison.
func workoutWording(sport string, n int, d [4]*int) string {
	if n < 3 || n > 5 || d[0] == nil || *d[0] < -1 || *d[0] > 1 {
		return ""
	}
	var subject, plural, many string
	switch sport {
	case "Теннис":
		subject, plural, many = "Игра в теннис", "игры", "игр"
	case "Ходьба":
		subject, plural, many = "Прогулка", "прогулки", "прогулок"
	default:
		return ""
	}
	count := plural
	if n == 5 {
		count = many
	}
	ref := []string{"в среднем за три предыдущие ", "в среднем за четыре предыдущие ", "в среднем за пять предыдущих "}[n-3] + count
	verb := []string{"заняла меньше времени", "заняла столько же времени", "длилась дольше"}[*d[0]+1]
	msg := subject + " " + verb + ", чем " + ref + "."
	if *d[0] == 0 {
		msg = subject + " " + verb + ", сколько " + ref + "."
	}
	if sport == "Ходьба" && *d[0] == 0 && d[3] != nil && *d[3] == 1 {
		msg += " За то же время удалось пройти больше."
	}
	if sport == "Теннис" && d[3] != nil && *d[3] == 1 {
		msg += " За игру удалось преодолеть большее расстояние."
	}
	if d[1] != nil && *d[1] >= -1 && *d[1] <= 1 {
		msg += " Средний пульс при этом " + []string{"был ниже.", "остался прежним.", "был выше."}[*d[1]+1]
	}
	return msg
}
