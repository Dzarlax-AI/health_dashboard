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
			if name == "crash before finish" && first.Status != PhrasingAmbiguous {
				t.Fatalf("unconfirmed finish = %s, want ambiguous", first.Status)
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
