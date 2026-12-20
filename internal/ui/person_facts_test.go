package ui

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

func TestPersonFactsAPIIsolation(t *testing.T) {
	first, schema, h := setupStage3UIHandler(t)
	ctx := t.Context()
	other := testdb.SchemaName("other_person")
	if err := testdb.CreateSchema(ctx, sharedTenantPool, other); err != nil {
		t.Fatal(err)
	}
	defer testdb.DropSchema(ctx, sharedTenantPool, other)
	pool, err := testdb.NewPool(ctx, testdb.DSN(t), other)
	if err != nil {
		t.Fatal(err)
	}
	second := storage.NewFromPool(pool)
	defer second.Close()
	if err := second.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}

	refresh := 0
	h.ConfigureCheckinRefresh(func(db *storage.DB, name string) {
		if db != first || name != schema {
			t.Fatal("refresh crossed profiles")
		}
		refresh++
	})
	request := func(db *storage.DB, name, method, id, body string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/api/person-facts?lang=ru&schema="+schema, strings.NewReader(body))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		h.personFacts(w, r.WithContext(ctxdb.WithDB(ctx, db, name)))
		if w.Code != want {
			t.Fatalf("%s got %d, want %d", method, w.Code, want)
		}
		return w.Body.Bytes()
	}
	list := func(db *storage.DB, name string, n int) []storage.PersonFact {
		t.Helper()
		var res clientapi.PersonFactsResponse
		if err := json.Unmarshal(request(db, name, "GET", "", "", 200), &res); err != nil {
			t.Fatal(err)
		}
		if len(res.Facts) != n || len(res.Options) != 4 || res.Options[0].DefaultDays != 28 || res.Options[3].DefaultDays != 7 {
			t.Fatalf("unexpected facts or options: %+v", res)
		}
		return res.Facts
	}
	for _, body := range []string{`{"code":"travel"}`, `{"code":"leg","days":0}`, `{"code":"leg","days":null}`, `{"code":"leg","days":91}`, `{"code":"cold","note":"text"}`, `{"code":"arm"} {}`} {
		request(first, schema, "POST", "", body, 400)
	}
	request(first, schema, "POST", "", `{"code":"leg","days":1}`, 200)
	f := list(first, schema, 1)[0]
	if f.Label != "Беречь ногу" || f.ExpiresOn == nil || *f.ExpiresOn != f.StartsOn {
		t.Fatal(f)
	}
	list(second, other, 0)
	request(second, other, "DELETE", f.ID, "", 404)
	list(first, schema, 1)
	request(first, schema, "DELETE", f.ID, "", 200)
	list(first, schema, 0)
	if refresh != 2 {
		t.Fatalf("refresh count %d", refresh)
	}
}

func TestPersonFactPromptHistory(t *testing.T) {
	row := storage.InboxRow{ContextReason: storage.PersonFactQuestion, ContextAllowed: []string{"nothing", "leg", "back", "arm", "cold"}, ContextCategory: "leg"}
	for lang, want := range map[string]string{"ru": "Беречь ногу", "en": "Go easy on my leg", "sr": "Da čuvam nogu"} {
		title, options, answer := contextPromptForAPI(lang, row)
		if title == "" || len(options) != 5 || options[1].ID != "leg" || options[1].Label != want || answer != want {
			t.Fatal(title, options, answer)
		}
	}
	row.ContextReason = storage.PersonFactRenew + "leg"
	row.ContextAllowed = []string{"yes", "no"}
	row.ContextCategory = "yes"
	if title, opts, answer := contextPromptForAPI("ru", row); !strings.Contains(title, "ногу") || len(opts) != 2 || answer != "Да" {
		t.Fatal(title, opts, answer)
	}
}
