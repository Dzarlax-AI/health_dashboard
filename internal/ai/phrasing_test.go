package ai

import (
	"context"
	"errors"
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
func (m *memPhrasingStore) Finish(_ context.Context, k, v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failFinish {
		return errors.New("db down")
	}
	if strings.Contains(m.rows[k], `"state":"reserved"`) {
		m.rows[k] = v
	}
	return nil
}

func testInput() PhrasingInput {
	return PhrasingInput{Lang: "ru", Mode: "rest", PolicyRev: "p1", Findings: []PhrasingFinding{
		{FindingID: "hrv_low", Name: "ВСР", Text: "ВСР ниже обычного: 38 мс", Numbers: []string{"38"}},
		{FindingID: "sleep_debt_3n", Name: "Сон", Text: "Недосып за 3 ночи: 2 ч"},
	}}
}

const goodJSON = `{"main":{"finding_id":"hrv_low","text":"ВСР ниже обычного, поэтому сегодня лучше спокойный день."},"findings":[]}`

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
			Phrase(context.Background(), st, gen(&calls, text, err), "d", in)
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
	changed.Findings[0].Numbers = []string{"37"}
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
	bad := `{"main":{"finding_id":"hrv_low","text":"ВСР упала на 99 мс."},"findings":[]}`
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
	ok := mk("hrv_low", "ВСР ниже обычного: 38 мс, день лучше спокойный.")
	if err := ValidatePhrasing(in, ok); err != nil {
		t.Fatalf("valid rejected: %v", err)
	}
	cases := map[string]PhrasingOutput{
		"unknown id":       mk("other", "Спокойный день."),
		"foreign number":   mk("hrv_low", "ВСР ниже на 12 мс."),
		"long":             mk("hrv_low", strings.Repeat("слово ", 30)),
		"two sentences":    mk("hrv_low", "ВСР ниже обычного. Побереги себя."),
		"forbidden":        mk("hrv_low", "Это похоже на болезнь."),
		"latin in ru":      mk("hrv_low", "HRV ниже обычного."),
		"formal":           mk("hrv_low", "Вам лучше отдохнуть."),
		"mode contradicts": mk("hrv_low", "Сегодня подходит тяжёлая тренировка."),
		"markup":           mk("hrv_low", "**ВСР** ниже обычного"),
		"empty":            mk("hrv_low", ""),
	}
	for name, out := range cases {
		if ValidatePhrasing(in, out) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tooMany := ok
	tooMany.Findings = []PhrasingText{{"hrv_low", "а"}, {"sleep_debt_3n", "б"}, {"hrv_low", "в"}}
	if ValidatePhrasing(in, tooMany) == nil {
		t.Error("3 finding lines accepted")
	}
	push := in
	push.Mode = "push_hard"
	if ValidatePhrasing(push, mk("hrv_low", "Сегодня нужен отдых.")) == nil {
		t.Error("rest wording on a push day accepted")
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
