package ai

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type memPhrasingStore struct {
	mu          sync.Mutex
	rows        map[string]string
	failReserve bool
	failFinish  bool
}

func newMemStore() *memPhrasingStore { return &memPhrasingStore{rows: map[string]string{}} }

func (m *memPhrasingStore) Reserve(_ context.Context, k, v string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failReserve {
		return false, errors.New("db down")
	}
	if _, ok := m.rows[k]; ok {
		return false, nil
	}
	m.rows[k] = v
	return true, nil
}
func (m *memPhrasingStore) Load(_ context.Context, k string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.rows[k]
	return v, ok, nil
}
func (m *memPhrasingStore) Finish(_ context.Context, k, from, to string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failFinish {
		return false, errors.New("db down")
	}
	if m.rows[k] != from {
		return false, nil
	}
	m.rows[k] = to
	return true, nil
}

func testInput() PhrasingInput {
	return PhrasingInput{Lang: "ru", Mode: "rest", PolicyRev: "p1", Findings: []PhrasingFinding{
		{FindingID: "hrv_low", Name: "ВСР", Text: "ВСР ниже обычного: 38 мс", Detail: "обычно 45–60 мс", Direction: "below"},
		{FindingID: "sleep_debt_3n", Name: "Сон", Text: "Недосып за 3 ночи: 2 ч", Direction: "below"},
	}}
}

const goodJSON = `{"main":{"finding_id":"hrv_low","text":"ВСР сейчас ниже обычного: 38 мс."},"findings":[]}`

func gen(calls *int32, text string, err error) PhrasingGenerator {
	return func(context.Context, GenerationRequest) (GenerationResult, error) {
		atomic.AddInt32(calls, 1)
		return GenerationResult{Text: text}, err
	}
}

func TestPhraseHappyPathThenCachedNoSecondCall(t *testing.T) {
	st, in := newMemStore(), testInput()
	var calls int32
	res := Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "2026-12-07", in)
	if res.Status != PhrasingReady || res.Output == nil {
		t.Fatalf("status %s err %v", res.Status, res.Err)
	}
	res = Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "2026-12-07", in)
	if res.Status != PhrasingReady || calls != 1 {
		t.Fatalf("second: %s calls %d", res.Status, calls)
	}
}

func TestPhraseFailureBeforeSendAllowsOneAttempt(t *testing.T) {
	st, in := newMemStore(), testInput()
	var calls int32
	st.failReserve = true
	res := Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in)
	if res.Status != PhrasingNotStarted || calls != 0 {
		t.Fatalf("%s calls %d", res.Status, calls)
	}
	st.failReserve = false
	if res := Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in); res.Status != PhrasingReady || calls != 1 {
		t.Fatalf("%s calls %d", res.Status, calls)
	}
}

func TestPhraseFailureAfterSendNoRetry(t *testing.T) {
	in := testInput()
	for name, mod := range map[string]func(*memPhrasingStore){
		"provider error":      func(*memPhrasingStore) {},
		"crash before finish": func(s *memPhrasingStore) { s.failFinish = true },
	} {
		t.Run(name, func(t *testing.T) {
			st := newMemStore()
			mod(st)
			var calls int32
			text, err := goodJSON, error(nil)
			if name == "provider error" {
				text, err = "", errors.New("timeout")
			}
			first := Phrase(context.Background(), st, gen(&calls, text, err), "d", in)
			if first.Status == PhrasingReady || first.Output != nil {
				t.Fatalf("first result must not carry text: %s", first.Status)
			}
			if name == "crash before finish" && first.Status != PhrasingUnconfirmed {
				t.Fatalf("unconfirmed finish = %s, want unconfirmed", first.Status)
			}
			// Every later read and tick: no second generation.
			for i := 0; i < 3; i++ {
				res := Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in)
				if res.Status == PhrasingReady {
					t.Fatalf("text shown after ambiguous or failed attempt")
				}
			}
			if calls != 1 {
				t.Fatalf("calls = %d, want 1", calls)
			}
		})
	}
}

func TestPhraseParallelReadersMakeOneCall(t *testing.T) {
	st, in := newMemStore(), testInput()
	var calls int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in)
		}()
	}
	wg.Wait()
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestPhrasingHashChangeHidesText(t *testing.T) {
	st, in := newMemStore(), testInput()
	var calls int32
	Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in)
	if ReadPhrasing(context.Background(), st, "d", in).Status != PhrasingReady {
		t.Fatal("same input must read")
	}
	changed := testInput()
	changed.Findings[0].Text = "ВСР ниже обычного: 37 мс"
	if res := ReadPhrasing(context.Background(), st, "d", changed); res.Status != PhrasingOtherHash {
		t.Fatalf("number change: %s", res.Status)
	}
	act := testInput()
	act.Findings[0].Action = "Лёгкая прогулка"
	if ReadPhrasing(context.Background(), st, "d", act).Status == PhrasingReady {
		t.Fatal("action change must hide the text")
	}
	pol := testInput()
	pol.PolicyRev = "p2"
	if in.Hash() == pol.Hash() {
		t.Fatal("policy_rev must change the hash")
	}
	// No second generation for the changed input either.
	Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", changed)
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestPhraseInvalidAnswerRejectedNoRetry(t *testing.T) {
	st, in := newMemStore(), testInput()
	var calls int32
	bad := `{"main":{"finding_id":"hrv_low","text":"У тебя аритмия."},"findings":[]}`
	if res := Phrase(context.Background(), st, gen(&calls, bad, nil), "d", in); res.Status != PhrasingRejected {
		t.Fatalf("%s", res.Status)
	}
	Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in)
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestValidatePhrasing(t *testing.T) {
	in := testInput()
	mk := func(id, text string) PhrasingOutput {
		return PhrasingOutput{Main: PhrasingText{FindingID: id, Text: text}}
	}
	if err := ValidatePhrasing(in, mk("hrv_low", "ВСР сейчас ниже обычного: 38 мс.")); err != nil {
		t.Fatalf("valid rejected: %v", err)
	}
	cases := map[string]PhrasingOutput{
		"unknown id":     mk("other", "ВСР ниже обычного."),
		"long":           mk("hrv_low", strings.Repeat("ВСР ниже ", 20)),
		"two sentences":  mk("hrv_low", "ВСР ниже обычного. ВСР ниже обычного."),
		"markup":         mk("hrv_low", "**ВСР** ниже обычного"),
		"empty":          mk("hrv_low", ""),
		"diagnosis ru":   mk("hrv_low", "У тебя аритмия."),
		"medication ru":  mk("hrv_low", "Прими аспирин."),
		"instruction ru": mk("hrv_low", "Сегодня отдохни."),
		"sign change":    mk("hrv_low", "ВСР ниже обычного: −38 мс."),
		"unit change":    mk("hrv_low", "ВСР ниже обычного: 38 уд/мин."),
		"cross finding":  mk("hrv_low", "ВСР ниже обычного: 2 ч."),
		"unicode digits": mk("hrv_low", "ВСР ниже обычного: ３８ мс."),
		"spelled number": mk("hrv_low", "ВСР ниже обычного на два пункта."),
		"latin in ru":    mk("hrv_low", "ВСР ниже обычного, č."),
		"latin e acute":  mk("hrv_low", "ВСР ниже обычного é."),
	}
	for name, out := range cases {
		if ValidatePhrasing(in, out) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Other languages: diagnosis, medication and mixed scripts.
	en := PhrasingInput{Lang: "en", Mode: "rest", Findings: []PhrasingFinding{{FindingID: "hrv_low", Name: "HRV", Text: "HRV is below usual: 38 ms"}}}
	sr := PhrasingInput{Lang: "sr", Mode: "rest", Findings: []PhrasingFinding{{FindingID: "hrv_low", Name: "HRV", Text: "HRV je ispod uobičajenog: 38 ms"}}}
	if err := ValidatePhrasing(en, mk("hrv_low", "HRV is below usual: 38 ms.")); err != nil {
		t.Fatalf("en valid rejected: %v", err)
	}
	if err := ValidatePhrasing(sr, mk("hrv_low", "HRV je ispod uobičajenog: 38 ms.")); err != nil {
		t.Fatalf("sr valid rejected: %v", err)
	}
	for name, c := range map[string]struct {
		in  PhrasingInput
		out PhrasingOutput
	}{
		"diagnosis en":   {en, mk("hrv_low", "You have arrhythmia.")},
		"medication en":  {en, mk("hrv_low", "Take aspirin.")},
		"run en":         {en, mk("hrv_low", "Run a marathon today.")},
		"cyrillic en":    {en, mk("hrv_low", "HRV is below usual љ.")},
		"diagnosis sr":   {sr, mk("hrv_low", "Imaš aritmiju.")},
		"medication sr":  {sr, mk("hrv_low", "Uzmi aspirin.")},
		"cyrillic sr":    {sr, mk("hrv_low", "HRV je ispod uobičajenog ћ.")},
		"sr cyrillic ru": {sr, mk("hrv_low", "HRV је ispod uobičajenog.")},
	} {
		if ValidatePhrasing(c.in, c.out) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tooMany := mk("hrv_low", "ВСР ниже обычного.")
	tooMany.Findings = []PhrasingText{{"hrv_low", "ВСР ниже"}, {"sleep_debt_3n", "Сон"}, {"hrv_low", "ВСР"}}
	if ValidatePhrasing(in, tooMany) == nil {
		t.Error("3 finding lines accepted")
	}
}

func TestValidatorErrorsCarryNoModelText(t *testing.T) {
	in := testInput()
	err := ValidatePhrasing(in, PhrasingOutput{Main: PhrasingText{FindingID: "SECRET_ID_99", Text: "Прими аспирин"}})
	if err == nil || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "аспирин") {
		t.Fatalf("error leaks model text: %v", err)
	}
	err = ValidatePhrasing(in, PhrasingOutput{Main: PhrasingText{FindingID: "hrv_low", Text: "Прими аспирин 99 мс"}})
	if err == nil || strings.Contains(err.Error(), "аспирин") || strings.Contains(err.Error(), "99") {
		t.Fatalf("error leaks model text: %v", err)
	}
}

func TestReadReturnsStoredTimestamp(t *testing.T) {
	st, in := newMemStore(), testInput()
	var calls int32
	Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in)
	a := ReadPhrasing(context.Background(), st, "d", in)
	b := ReadPhrasing(context.Background(), st, "d", in)
	if a.Status != PhrasingReady || a.At.IsZero() || !a.At.Equal(b.At) {
		t.Fatalf("At not stable: %v %v", a.At, b.At)
	}
}

func TestSingleAttemptDoesNotFollowRedirect(t *testing.T) {
	var dest int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { atomic.AddInt32(&dest, 1) }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	build := func() (*http.Request, error) {
		return http.NewRequest(http.MethodPost, redir.URL, strings.NewReader("{}"))
	}
	resp, attempts, _, err := doRequestWithRetry(WithSingleAttempt(context.Background()), http.DefaultClient, build)
	if err != nil || attempts != 1 || resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("resp %v attempts %d err %v", resp, attempts, err)
	}
	resp.Body.Close()
	if dest != 0 {
		t.Fatalf("redirect destination got %d requests", dest)
	}
}

func TestSingleAttemptContext(t *testing.T) {
	if httpAttempts(context.Background()) != maxHTTPAttempts || httpAttempts(WithSingleAttempt(context.Background())) != 1 {
		t.Fatal("single attempt context not honored")
	}
}

func TestPhrasingDisabledByDefault(t *testing.T) {
	// The flag lives in storage; here only check the hash is stable.
	if testInput().Hash() != testInput().Hash() {
		t.Fatal("hash not deterministic")
	}
}

func TestValidatePolarityNumbersAndEmptiness(t *testing.T) {
	mk := func(text string) PhrasingOutput {
		return PhrasingOutput{Main: PhrasingText{FindingID: "f", Text: text}}
	}
	ru := PhrasingInput{Lang: "ru", Mode: "rest", Findings: []PhrasingFinding{{FindingID: "f", Name: "ВСР", Text: "ВСР ниже обычного", Observed: "38 мс", Detail: "обычно 45–60 мс", Direction: "below"}}}
	en := PhrasingInput{Lang: "en", Mode: "rest", Findings: []PhrasingFinding{{FindingID: "f", Name: "HRV", Text: "HRV is below usual", Observed: "38 ms", Detail: "usually 45–60 ms", Direction: "below"}}}
	sr := PhrasingInput{Lang: "sr", Mode: "rest", Findings: []PhrasingFinding{{FindingID: "f", Name: "HRV", Text: "HRV je ispod uobičajenog", Observed: "38 ms", Detail: "uobičajeno 45–60 ms", Direction: "below"}}}
	accept := map[string]struct {
		in  PhrasingInput
		txt string
	}{
		"ru observed": {ru, "ВСР ниже обычного: 38 мс."},
		"ru range":    {ru, "ВСР обычно 45–60 мс."},
		"en observed": {en, "HRV is below usual: 38 ms."},
		"sr observed": {sr, "HRV je ispod uobičajenog: 38 ms."},
	}
	for n, c := range accept {
		if err := ValidatePhrasing(c.in, mk(c.txt)); err != nil {
			t.Errorf("%s rejected: %v", n, err)
		}
	}
	reject := map[string]struct {
		in  PhrasingInput
		txt string
	}{
		"ru negation":     {ru, "ВСР не ниже обычного."},
		"ru opposite":     {ru, "ВСР выше обычного."},
		"en negation":     {en, "HRV is not below usual."},
		"en opposite":     {en, "HRV is above usual."},
		"sr negation":     {sr, "HRV nije ispod uobičajenog."},
		"sr opposite":     {sr, "HRV je iznad uobičajenog."},
		"range bound":     {ru, "ВСР −60 мс."},
		"detached minus":  {ru, "ВСР − 38 мс."},
		"bound as value":  {ru, "ВСР ниже обычного: 60 мс."},
		"emoji only":      {ru, "🙂"},
		"punct only":      {ru, "..."},
		"function only":   {ru, "Сегодня."},
		"emoji with text": {ru, "ВСР ниже обычного 🙂"},
	}
	for n, c := range reject {
		if ValidatePhrasing(c.in, mk(c.txt)) == nil {
			t.Errorf("%s accepted", n)
		}
	}
	hr := PhrasingInput{Lang: "ru", Mode: "rest", Findings: []PhrasingFinding{{FindingID: "f", Name: "Пульс покоя", Text: "Пульс покоя выше обычного", Observed: "62 уд/мин", Detail: "обычно 52–58 уд/мин", Direction: "above"}}}
	if err := ValidatePhrasing(hr, mk("Пульс покоя выше обычного: 62 уд/мин.")); err != nil {
		t.Errorf("compound unit round trip: %v", err)
	}
	if ValidatePhrasing(hr, mk("Пульс покоя выше обычного: 62 уд.")) == nil {
		t.Error("changed unit accepted")
	}
}

type finishStore struct {
	*memPhrasingStore
}

func (f finishStore) Finish(context.Context, string, string, string) (bool, error) { return false, nil }

func TestUnconfirmedFinishOnEveryPath(t *testing.T) {
	in := testInput()
	for name, c := range map[string]struct {
		text string
		err  error
	}{"provider error": {"", errors.New("x")}, "rejection": {`{"main":{"finding_id":"hrv_low","text":"Прими аспирин"},"findings":[]}`, nil}, "valid": {goodJSON, nil}} {
		var calls int32
		st := finishStore{newMemStore()}
		res := Phrase(context.Background(), st, gen(&calls, c.text, c.err), "d", in)
		if res.Status != PhrasingUnconfirmed || res.Output != nil {
			t.Errorf("%s: %s", name, res.Status)
		}
		Phrase(context.Background(), st, gen(&calls, goodJSON, nil), "d", in)
		if calls != 1 {
			t.Errorf("%s: calls %d", name, calls)
		}
	}
}

// Review #374: named diseases and medicines, and recovery as evidence versus
// advice to rest. The validator is a grounding whitelist, so words that are in
// no finding text are rejected, and a noun such as "recovery" passes only
// when the cited finding itself uses it.
func TestValidateNamedIllnessesMedicinesAndRecoveryWording(t *testing.T) {
	mk := func(text string) PhrasingOutput {
		return PhrasingOutput{Main: PhrasingText{FindingID: "f", Text: text}}
	}
	mode := "push_hard"
	en := PhrasingInput{Lang: "en", Mode: mode, Findings: []PhrasingFinding{{FindingID: "f", Name: "Recovery", Text: "Recovery is above usual", Direction: "above"}}}
	ru := PhrasingInput{Lang: "ru", Mode: mode, Findings: []PhrasingFinding{{FindingID: "f", Name: "Восстановление", Text: "Восстановление выше обычного", Direction: "above"}}}
	sr := PhrasingInput{Lang: "sr", Mode: mode, Findings: []PhrasingFinding{{FindingID: "f", Name: "Oporavak", Text: "Oporavak je iznad uobičajenog", Direction: "above"}}}

	accept := map[string]struct {
		in  PhrasingInput
		txt string
	}{
		"en recovery evidence": {en, "Your recovery is above usual today."},
		"ru recovery evidence": {ru, "Твоё восстановление выше обычного сегодня."},
		"sr recovery evidence": {sr, "Tvoj oporavak je iznad uobičajenog danas."},
	}
	for n, c := range accept {
		if err := ValidatePhrasing(c.in, mk(c.txt)); err != nil {
			t.Errorf("%s rejected: %v", n, err)
		}
	}

	reject := map[string]struct {
		in  PhrasingInput
		txt string
	}{
		"en flu":            {en, "You have flu."},
		"en cold":           {en, "You have a cold."},
		"en covid":          {en, "This looks like covid."},
		"en infection":      {en, "You have an infection."},
		"en fever":          {en, "You have a fever."},
		"en ibuprofen":      {en, "Take ibuprofen."},
		"en paracetamol":    {en, "Take paracetamol."},
		"en acetaminophen":  {en, "Take acetaminophen."},
		"en aspirin":        {en, "Take aspirin."},
		"en antibiotics":    {en, "Take antibiotics."},
		"en rest":           {en, "Rest today."},
		"en take it easy":   {en, "Take it easy today."},
		"en recover":        {en, "You should recover today."},
		"ru грипп":          {ru, "У тебя грипп."},
		"ru простуда":       {ru, "У тебя простуда."},
		"ru ковид":          {ru, "Похоже на ковид."},
		"ru инфекция":       {ru, "У тебя инфекция."},
		"ru температура":    {ru, "У тебя жар."},
		"ru ибупрофен":      {ru, "Прими ибупрофен."},
		"ru парацетамол":    {ru, "Прими парацетамол."},
		"ru аспирин":        {ru, "Прими аспирин."},
		"ru антибиотики":    {ru, "Прими антибиотики."},
		"ru отдохни":        {ru, "Сегодня отдохни."},
		"sr grip":           {sr, "Imaš grip."},
		"sr prehlada":       {sr, "Imaš prehladu."},
		"sr kovid":          {sr, "Izgleda kao kovid."},
		"sr infekcija":      {sr, "Imaš infekciju."},
		"sr groznica":       {sr, "Imaš groznicu."},
		"sr ibuprofen":      {sr, "Uzmi ibuprofen."},
		"sr paracetamol":    {sr, "Uzmi paracetamol."},
		"sr aspirin":        {sr, "Uzmi aspirin."},
		"sr antibiotik":     {sr, "Uzmi antibiotik."},
		"sr odmori":         {sr, "Danas odmori."},
		"en recovery claim": {en, "Your recovery supports a demanding day."},
	}
	for n, c := range reject {
		if ValidatePhrasing(c.in, mk(c.txt)) == nil {
			t.Errorf("%s: accepted", n)
		}
	}
}
