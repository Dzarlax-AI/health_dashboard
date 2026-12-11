package health

// Serbian copy rules (see i18n_copy_test.go): informal «ti», meaning before
// the number, and every warning ends with an action. Heart-rate variability
// is «varijabilnost pulsa (HRV)» on first mention and «HRV» afterwards.
var sr = LangStrings{
	"admin_notify_daytime_title":   "Važne promene tokom dana",
	"admin_notify_daytime_enabled": "Uključi dnevne poruke",
	"admin_notify_daytime_hint":    "Podrazumevano isključeno. Najviše dve poruke dnevno, sa razmakom od najmanje sat vremena. Koristi se tvoja vremenska zona. Uobičajena potrošnja energije ne pokreće poruku.",
	"admin_notify_daytime_start":   "Od (sat)",
	"admin_notify_daytime_end":     "Do (sat)",
	"admin_notify_save_error":      "Podešavanja nisu sačuvana. Proveri sate za dnevne poruke i pokušaj ponovo.",
	"ai_block_energy_header":       "Energija",

	"readiness_optimal": "Optimalno",
	"readiness_fair":    "Umereno",
	"readiness_low":     "Niska",
	"tip_optimal":       "Dobar dan za trening ili važne zadatke.",
	"tip_fair":          "Neki pokazatelji su malo drugačiji nego obično. Umerena aktivnost je dobar izbor.",
	"tip_low":           "Danas je oporavak na prvom mestu: pij vodu, odmaraj i preskoči intenzivne treninge.",

	// Jedna preporuka na glavnom ekranu.
	"dashboard_guidance_summary_push_hard":              "Danas imaš snage za ozbiljniji napor.",
	"dashboard_guidance_summary_moderate":               "Danas zadrži udoban tempo.",
	"dashboard_guidance_summary_active_recovery":        "Danas izaberi lagano kretanje i odmor.",
	"dashboard_guidance_summary_rest":                   "Danas stavi oporavak na prvo mesto.",
	"dashboard_guidance_reason_readiness_pending":       "Podaci o oporavku još stižu, pa je danas bolje uobičajeno opterećenje bez teškog treninga.",
	"dashboard_guidance_reason_readiness_capped":        "Oporavak je ograničen: {cap}. Zato je danas bolje uobičajeno opterećenje bez teškog treninga.",
	"dashboard_guidance_cap_stress_headline":            "telo pod opterećenjem",
	"dashboard_guidance_cap_sleep_debt_headline":        "nakupljen nedostatak sna",
	"dashboard_guidance_cap_illness_suspicion_high":     "znaci moguće bolesti",
	"dashboard_guidance_cap_illness_suspicion_moderate": "nagoveštaj moguće bolesti",
	"dashboard_guidance_cap_generic":                    "drugo ograničenje",
	"dashboard_guidance_reason_sleep_partial":           "San je zabeležen, ali deo detalja nedostaje, pa je danas bolje uobičajeno opterećenje bez teškog treninga.",
	"dashboard_guidance_reason_sleep_low":               "Zapis sna je još nepotpun, pa je danas bolje uobičajeno opterećenje bez teškog treninga.",
	"dashboard_guidance_reason_sleep_missing":           "San od prošle noći još nije stigao sa sata, pa danas preskoči težak trening. Otvori aplikaciju na telefonu da osvežiš podatke.",

	// Per-section status labels (BriefingSection.Status) — surfaced via
	// EnrichLabels so iOS / web consumers don't maintain a parallel i18n
	// table for the good/fair/low enum.
	"section_status_good": "Dobro",
	"section_status_fair": "Srednje",
	"section_status_low":  "Nisko",

	"sec_recovery": "Oporavak",
	"sec_sleep":    "San",
	"sec_activity": "Aktivnost",
	"sec_cardio":   "Srce i disanje",

	// AI block headers — see i18n_en.go for the rationale on keeping
	// these independent of the sec_* section names.
	"ai_block_sleep_header":          "San",
	"ai_block_yesterday_header":      "Juče",
	"ai_block_recovery_header":       "Oporavak",
	"ai_block_recommendation_header": "Plan za danas",

	"lbl_hrv":        "Varijabilnost pulsa (HRV)",
	"lbl_vs_avg":     "prema proseku",
	"lbl_resting_hr": "Puls u mirovanju",
	"lbl_duration":   "Trajanje",
	"lbl_deep_sleep": "Duboki san",
	"lbl_rem":        "REM san",
	"lbl_nap_badge":  "+%d min dremke",
	"lbl_steps":      "Koraci",
	"lbl_active_cal": "Aktivne kalorije",
	"lbl_exercise":   "Vežbanje",
	"lbl_blood_o2":   "Kiseonik u krvi",
	"lbl_vo2":        "Kardio kondicija (VO2 max)",
	"lbl_resp":       "Frekvencija disanja",

	"hrv_note_stable": "otprilike kao obično",
	"hrv_note_good":   "iznad uobičajenog — dobar znak",
	"hrv_note_low":    "ispod uobičajenog — moguć umor",

	"rhr_note_normal": "otprilike kao obično",
	"rhr_note_low":    "niže nego obično — telo se dobro odmorilo",
	"rhr_note_high":   "više nego obično — moguć stres ili nepotpun oporavak",

	"rec_summary_good":              "Oporavak je dobar, telo je spremno za aktivnost.",
	"rec_summary_fair":              "Oporavak je umeren. Danas zadrži udoban tempo.",
	"rec_summary_low":               "Telu treba više odmora. Danas se ne preopterećuj.",
	"rec_summary_fair_stress":       "HRV i puls u mirovanju pojedinačno izgledaju u redu, ali drugi pokazatelji ukazuju na nakupljeno opterećenje. Danas uspori malo.",
	"rec_summary_fair_stress_night": "HRV i puls u snu pojedinačno izgledaju u redu, ali drugi pokazatelji ukazuju na nakupljeno opterećenje. Danas uspori malo.",

	"sleep_dur_stable": "otprilike kao obično",
	"sleep_dur_more":   "više nego obično — odlično",
	"sleep_dur_less":   "manje nego obično",

	"sleep_deep_good": "dobar udeo dubokog sna",
	"sleep_deep_low":  "malo dubokog sna, a baš on obnavlja telo",

	"sleep_rem_good": "uobičajen udeo REM sna",
	"sleep_rem_low":  "mali udeo REM sna",

	// Sleep regularity detail
	"lbl_sleep_regularity": "Doslednost rasporeda sna",
	"sleep_reg_regular":    "ležeš veoma redovno — to je dobro za energiju",
	"sleep_reg_moderate":   "vreme spavanja malo varira — pokušaj da ležeš u isto vreme",
	"sleep_reg_irregular":  "vreme spavanja mnogo varira — stalan raspored pomaže da se naspavaš",

	"sleep_summary_good": "U proseku %s po noći — spavaš dobro.",
	"sleep_summary_fair": "U proseku %s po noći — pristojno, ali može bolje.",
	"sleep_summary_low":  "U proseku samo %s po noći. Pokušaj da ležeš ranije.",

	"steps_note_normal": "otprilike kao obično",
	"steps_note_good":   "aktivnije nego obično — samo nastavi",
	"steps_note_low":    "primetno manje koraka nego obično",

	"cal_note_high":   "više nego obično",
	"cal_note_low":    "manje nego obično",
	"cal_note_normal": "otprilike kao obično",

	"ex_note_good": "dnevna preporuka je ispunjena",
	"ex_note_low":  "cilj je 30 minuta aktivnosti dnevno",

	"act_summary_good": "U proseku %s koraka dnevno — aktivnost je dobra.",
	"act_summary_fair": "Oko %s koraka dnevno — malo manje nego obično.",
	"act_summary_low":  "Samo %s koraka dnevno. Pokušaj danas da se više krećeš.",

	"spo2_note_good": "u normali",
	"spo2_note_low":  "malo nisko — vredi pratiti",

	"vo2_note_stable":  "kardio kondicija je stabilna",
	"vo2_note_good":    "raste — kondicija ti se popravlja",
	"vo2_note_decline": "blagi pad — nastavi sa kardio treninzima",

	"resp_note_normal":  "u normali (12–20)",
	"resp_note_outside": "van uobičajenog opsega — prati kako se osećaš",

	"cardio_summary_good": "Pokazatelji srca i disanja su u normali.",
	"cardio_summary_fair": "Neki pokazatelji su malo odstupili — nastavi da pratiš.",
	"cardio_summary_low":  "Nekoliko pokazatelja traži pažnju. Bilo bi dobro da se javiš lekaru.",

	"unit_steps_day": "%s/dan",
	"unit_min_day":   "%s min/dan",
	"unit_hrs_night": "%s po noći",
	"unit_pct_total": "%.0f%% od ukupnog",
	"unit_ms":        "ms",
	"unit_bpm":       "otk/min",
	"unit_steps":     "koraka",
	"unit_kcal":      "kcal",
	"unit_min":       "min",

	// Durations: hours and minutes, never decimal hours.
	"fmt_duration_hm": "%d h %d min",
	"fmt_duration_h":  "%d h",
	"fmt_duration_m":  "%d min",

	// Headline (cross-metric signal of the day)
	"headline_stress_title":                              "Telo je pod opterećenjem",
	"headline_stress_detail":                             "Više pokazatelja istovremeno ukazuje na opterećenje: %s. Danas smanji intenzitet.",
	"headline_part_rhr":                                  "puls u mirovanju %.0f otk/min (%.0f više nego obično)",
	"headline_part_night_hr":                             "puls u snu %.0f otk/min (%.0f više nego obično)",
	"headline_part_hrv":                                  "varijabilnost pulsa (HRV) %.0f ms — niže nego obično",
	"headline_part_sleep":                                "san %s",
	"headline_part_awake":                                "budno noću %s",
	"headline_sleep_debt_title":                          "Manjak sna",
	"headline_sleep_debt_detail":                         "Prošle noći %s, manje od 7 h. Jedna kratka noć nije problem; pokušaj večeras da legneš ranije.",
	"headline_stable_title":                              "Danas je sve u redu",
	"headline_stable_detail":                             "Glavni pokazatelji su blizu tvojih uobičajenih. Ništa ne treba menjati.",
	"headline_dev_heart_rate_variability_above_baseline": "Varijabilnost pulsa (HRV) iznad uobičajenog",
	"headline_dev_heart_rate_variability_below_baseline": "Varijabilnost pulsa (HRV) ispod uobičajenog",
	"headline_dev_resting_heart_rate_above_baseline":     "Puls u mirovanju viši nego obično",
	"headline_dev_resting_heart_rate_below_baseline":     "Puls u mirovanju niži nego obično",
	"headline_dev_night_heart_rate_above_baseline":       "Puls u snu viši nego obično",
	"headline_dev_night_heart_rate_below_baseline":       "Puls u snu niži nego obično",
	"headline_dev_sleep_total_above_baseline":            "San je bio duži nego obično",
	"headline_dev_sleep_total_below_baseline":            "San je bio kraći nego obično",
	"headline_dev_generic":                               "Nešto je drugačije nego obično",
	"headline_dev_detail":                                "Danas %s, obično oko %s.",
	"headline_dev_action_positive":                       "Ništa ne treba menjati.",
	"headline_dev_action_info":                           "Ako si umoran ili umorna, uspori.",
	"headline_dev_action_warning":                        "Danas je lak dan.",

	// Energy Bank (action prescription)
	"energy_label":          "Energija",
	"energy_hourly_label":   "Poslednja 72 sata",
	"energy_capacity_label": "Energija za danas",
	"energy_current_label":  "Dostupno sada",
	"energy_drain_label":    "Već potrošeno",
	"trend_vs_7d":           "prema 7 d",
	"trend_vs_30d":          "prema 30 d",

	"energy_verdict_push_hard":        "Može jače",
	"energy_availability_preliminary": "preliminarno",
	"energy_verdict_moderate":         "Umeren dan",
	"energy_verdict_active_recovery":  "Lagan oporavak",
	"energy_verdict_rest":             "Dan odmora",

	"energy_reason_full_capacity": "Oporavak je dobar i ima dovoljno energije za jači trening. Ako si umoran ili umorna, i uobičajen tempo je u redu.",
	"energy_reason_optimal":       "Energije ima dovoljno i nema znakova stresa — običan trening je u redu.",
	"energy_reason_low_capacity":  "Telu je danas potreban lakši dan. Drži opterećenje laganim.",
	"energy_reason_high_stress":   "Telo je danas pod opterećenjem: pokazatelji srca se razlikuju od uobičajenih. Preskoči teške treninge.",
	"energy_reason_acwr_spike":    "Danas je već bilo mnogo aktivnosti: %.0f%% uobičajenog dana ovog meseca. Težak trening bi bio previše.",

	// v2.2 stress-flag verdict overrides — STRESS_MEASUREMENT.md §4.3.
	"energy_reason_illness_signature":           "Temperatura, disanje i HRV zajedno ukazuju da se telo možda bori sa infekcijom. Danas se odmori i prati kako se osećaš.",
	"energy_reason_recovery_debt":               "Tokom noći HRV je bio niži, a puls u mirovanju viši nego obično. Mogući uzroci: opterećenje, alkohol, kasni obrok ili početak bolesti. Danas neka dan bude lagan.",
	"energy_reason_rebound_addon":               "Puls je bio povišen, ali je HRV iznad uobičajenog — to je znak oporavka, ne stresa.",
	"energy_reason_illness_suspicion_moderate":  "Telo pokazuje znake moguće bolesti, pa je danas bolje samo lagana aktivnost.",
	"energy_reason_illness_suspicion_high":      "Više znakova liči na početak bolesti, pa se danas odmori.",
	"illness_reason_autonomic_moderate":         "Poslednjih dana telo je više puta bilo pod pojačanim opterećenjem i pri uobičajenoj aktivnosti. To se dešava pre bolesti ili tokom oporavka. Ovo nije dijagnoza.",
	"illness_reason_autonomic_low":              "Jedan pokazatelj opterećenja tela je izvan uobičajenog opsega. Ovo nije dijagnoza.",
	"illness_reason_high":                       "Više pokazatelja sa sata liči na znake respiratornog opterećenja ili bolesti. Ovo nije dijagnoza.",
	"illness_reason_moderate":                   "Deo pokazatelja sa sata liči na znake respiratornog opterećenja ili bolesti. Ovo nije dijagnoza.",
	"illness_reason_low":                        "Jedan pokazatelj sa sata je malo izvan uobičajenog opsega. Ovo nije dijagnoza.",
	"illness_reason_none":                       "Pokazatelji sa sata ne ukazuju na respiratorno opterećenje ili bolest.",
	"energy_reason_autonomic_prodrome_moderate": "Poslednjih dana telo je više puta bilo pod pojačanim opterećenjem, pa je danas bolje samo lagana aktivnost.",

	// v2.2 hero-row stress-flag chips.
	"stress_flags_aria":                         "Signali opterećenja",
	"stress_flag_illness_signature_label":       "Znaci bolesti",
	"stress_flag_illness_signature_desc":        "Temperatura, disanje i HRV su se promenili kao kad se razboliš. Odmori se i prati kako se osećaš.",
	"stress_flag_recovery_debt_label":           "Slabiji oporavak tokom noći",
	"stress_flag_recovery_debt_desc":            "Telo se tokom noći nije potpuno oporavilo: HRV je niži, a puls u mirovanju viši nego obično. Danas je lak dan.",
	"stress_flag_parasympathetic_rebound_label": "Oporavak u toku",
	"stress_flag_parasympathetic_rebound_desc":  "Puls je povišen, ali je HRV iznad uobičajenog — telo se oporavlja, to nije stres. Ništa ne treba da radiš.",
	"stress_flag_acute_stress_label":            "Kratak skok pulsa",
	"stress_flag_acute_stress_desc":             "Oko sat vremena puls je bio primetno viši nego obično. Ništa ne treba da radiš.",
	"stress_flag_sustained_load_label":          "Dugo opterećenje",
	"stress_flag_sustained_load_desc":           "Puls je 4 sata ili duže zaredom bio viši nego obično. Napravi pauzu.",
	"stress_flag_stale_stress_label":            "Malo podataka o pulsu",
	"stress_flag_stale_stress_desc":             "Sat je zabeležio puls za manje od 8 sati, pa dnevno opterećenje nije uračunato. Nosi sat tokom dana za tačniju procenu.",
	"stress_flag_data_accruing_label":           "Dan je u toku",
	"stress_flag_data_accruing_desc":            "Opterećenje srca procenićemo kad sat zabeleži oko 8 sati pulsa. Ništa ne treba da radiš.",
	"stress_flag_calibration_warmup_label":      "Još te upoznajemo",
	"stress_flag_calibration_warmup_desc":       "Potrebno je još nekoliko dana podataka da znamo šta je za tebe normalno. Do tada saveti mogu biti oprezni.",

	// Subjective morning check-in (inbox prompt).
	"checkin_prompt_text":        "Kako se osećaš jutros?",
	"checkin_btn_great":          "Odlično",
	"checkin_btn_ok":             "Normalno",
	"checkin_btn_meh":            "Onako",
	"checkin_btn_sick":           "Nisam dobro",
	"checkin_ack_great":          "Zabeleženo: odlično. Lep dan.",
	"checkin_ack_ok":             "Zabeleženo: normalno.",
	"checkin_ack_meh":            "Zabeleženo: onako. Čuvaj se danas.",
	"checkin_ack_sick":           "Zabeleženo: nisi dobro. Odmaraj.",
	"checkin_ack_saved":          "Hvala, odgovor je sačuvan.",
	"checkin_ack_late":           "Hvala, odgovor je sačuvan.",
	"wake_feedback_prompt":       "Izgleda da je buđenje bilo u %s. Da li je tačno?",
	"wake_feedback_btn_yes":      "Da",
	"wake_feedback_btn_earlier":  "Ranije",
	"wake_feedback_btn_later":    "Kasnije",
	"wake_feedback_btn_returned": "Posle sam opet spavao/la",
	"wake_feedback_ack_yes":      "Hvala, vreme buđenja je potvrđeno.",
	"wake_feedback_ack_adjust":   "Hvala, ovako ćemo tačnije prepoznati vreme buđenja.",

	// Proactive context prompts. Answers are categorical only; never store
	// free text or the concrete real-world event behind the anomaly.
	"context_prompt_low_sleep_text":           "Poslednji san je bio primetno kraći nego obično. Da li se desilo nešto posebno?",
	"context_prompt_btn_poor_sleep_context":   "Loše sam spavao/la",
	"context_prompt_btn_stress_context":       "Stres",
	"context_prompt_btn_travel_context":       "Putovanje",
	"context_prompt_btn_unknown_context":      "Ne znam",
	"context_prompt_btn_skip_context":         "Preskoči",
	"context_prompt_ack_saved":                "Sačuvano, uzećemo u obzir u sledećim izveštajima.",
	"context_prompt_ack_skipped":              "Ništa nije sačuvano.",
	"context_prompt_ack_expired":              "Ovo pitanje više nije aktuelno.",
	"context_prompt_label_poor_sleep_context": "Označeno: loš san.",
	"context_prompt_label_stress_context":     "Označeno: stres.",
	"context_prompt_label_travel_context":     "Označeno: putovanje.",
	"context_prompt_label_unknown_context":    "Označeno: razlog nepoznat.",
	"tg_context_notes":                        "Tvoje oznake",

	"energy_note_capacity":              "jutarnja energija: ostatak od juče plus san (%s)",
	"energy_component_morning_capacity": "Jutarnja energija",
	"energy_component_activity_load":    "Aktivnost danas i uobičajena za mesec",
	"energy_component_autonomic_stress": "Opterećenje tela (puls u mirovanju i HRV)",

	"details": "Detalji",

	// Report sections
	"tg_morning_header":              "Jutarnji izveštaj",
	"tg_evening_header":              "Dan dosad",
	"tg_readiness":                   "Oporavak",
	"tg_preliminary":                 "Preliminarno",
	"tg_readiness_today":             "danas",
	"tg_readiness_trend":             "za 7 dana",
	"tg_today":                       "Danas dosad",
	"tg_morning_today":               "Danas",
	"tg_morning_metrics":             "Najvažnije",
	"tg_morning_metrics_preliminary": "Energija i oporavak se još mogu promeniti: noć možda nije zabeležena u potpunosti.",
	"tg_morning_as_of_date":          "Prema podacima od %s",
	"tg_morning_metrics_as_of_date":  "Energija i oporavak se još mogu promeniti: izveštaj koristi podatke od %s.",
	"tg_sleep_average":               "prosek poslednjih noći (do 7)",
	"tg_morning_why":                 "Zašto",
	"tg_morning_updated":             "Ažurirano",
	"tg_source_watch":                "Sat",
	"tg_source_activity":             "Aktivnost",
	"tg_source_sleep":                "San",
	"tg_yesterday":                   "Juče",
	"tg_recommendation":              "Plan za danas",
	"tg_alerts":                      "Obrati pažnju",
	"tg_sources":                     "Izvori",
	"tg_energy":                      "Energija",
	"tg_energy_morning":              "Ujutru je bilo %d",
	"tg_energy_morning_dated":        "Ujutru %s je bilo %d",
	"score_of_100":                   "%d od 100",
	"tg_no_data":                     "Još nema svežih podataka.",
	"tg_warn_stale":                  "<i>Poslednji podaci su od pre %d dan(a). Otvori aplikaciju na telefonu da pošalješ nove.</i>",
	"tg_warn_no_sleep":               "<i>Još nema sna za prošlu noć. Otvori aplikaciju na telefonu da osvežiš podatke.</i>",
	"tg_warn_no_activity":            "<i>Još nema podataka o aktivnosti za danas.</i>",
	"tg_latest_activity":             "Poslednja aktivnost · %s",
	"tg_vs_yesterday_up":             "+%.0f%% u odnosu na juče",
	"tg_vs_yesterday_down":           "%.0f%% u odnosu na juče",

	// Per-metric "device off" banners
	"tg_watch_off":     "🔕 <b>Apple Watch ne šalje podatke</b> već %s, pa se oporavak ne može proceniti. Stavi sat i podaci će se pojaviti.",
	"tg_phone_off":     "📵 <b>Telefon ne šalje korake</b> već %s, pa je aktivnost preskočena. Otvori aplikaciju na telefonu da osvežiš podatke.",
	"tg_sleep_silence": "😴 <b>San nije zabeležen</b> — poslednja noć sa podacima bila je pre %s. Nosi sat i noću.",
	"tg_dur_hours":     "%d h",
	"tg_dur_days":      "%d dana",

	// Weekly data-quality digest (operator only).
	"tg_digest_header":     "🔬 Kvalitet podataka za nedelju",
	"tg_digest_clean":      "Sve je u redu: u poslednjih %d dana nije bilo čudnih merenja.",
	"tg_digest_impossible": "🚫 <b>Merenja koja ne mogu biti tačna</b> (greške senzora, ne ulaze u proračune)",
	"tg_digest_suspect":    "⚠️ <b>Neobična merenja</b>: daleko van uobičajenog opsega, ne ulaze u proračune",
	"tg_digest_missed":     "😴 <b>Noći bez podataka o snu</b>",
	"tg_digest_watch_off":  "🔕 <b>Sat nije nošen</b> oko %d h ove nedelje",
	"tg_digest_more_in_ui": "<i>Detalji su na administratorskoj stranici.</i>",

	// Onboarding nudge (operator only).
	"tg_energy_backfill_nudge_header": "📊 Saveti mogu bolje da ti odgovaraju",
	"tg_energy_backfill_nudge_body":   "Imaš {complete} dana pune istorije, ali je energija izračunata samo za {backfilled} od njih. Dok se istorija ne preračuna, saveti „odmor / umereno / jače“ koriste prosečne pragove umesto tvojih i mogu biti netačni.",
	"tg_energy_backfill_nudge_cta":    "Otvori Podešavanja → preračunavanje istorije energije",

	// Monthly stress-validation nudge (operator only) — STRESS_MEASUREMENT.md §4.5.
	"tg_stress_validation_header": "🎯 Procena stresa je proverena",
	"tg_stress_validation_body":   "Provera procene stresa je dala rezultat <b>{verdict}</b>. {reason} Sada stres može da se računa u potrošnju energije: uključi <code>settings.energy.stress_drain_enabled</code> u administratorskim podešavanjima.",
	"tg_stress_validation_cta":    "Otvori administratorsku stranicu → provera procene stresa",
}
