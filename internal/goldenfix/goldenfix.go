// Package goldenfix reads and compares golden fixtures that pin the output of
// the dbt macros. The fixtures were generated once from the former Go
// implementations, which are deleted; the macros are the only formula source.
//
// Floats are rounded to 1e-9 when written (arm64 uses FMA, amd64 does not, so
// the last bit differs) and compared with a 1e-9 tolerance. Integers and
// strings must match exactly.
package goldenfix

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// Tolerance is the absolute float tolerance of every comparison.
const Tolerance = 1e-9

// Dir is the fixture directory shared by the experiments and the packages.
// HEALTH_GOLDEN_DIR overrides it; otherwise it is found from the module root,
// the nearest directory above the working directory that holds go.mod. It
// does not use the source path of this file, so builds with -trimpath work.
func Dir() string {
	if dir := os.Getenv("HEALTH_GOLDEN_DIR"); dir != "" {
		return dir
	}
	rel := filepath.Join("experiments", "dbt_metrics", "fixtures", "golden")
	wd, err := os.Getwd()
	if err != nil {
		return rel
	}
	for dir := wd; ; {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, rel)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return rel
		}
		dir = parent
	}
}

// Normalize converts any value to its JSON tree with floats rounded to 1e-9.
func Normalize(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return roundTree(out), nil
}

func roundTree(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = roundTree(e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = roundTree(e)
		}
		return x
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return json.Number(fmt.Sprint(i))
		}
		f, _ := x.Float64()
		return json.Number(fmt.Sprint(math.Round(f*1e9) / 1e9))
	}
	return v
}

// Read loads <Dir>/<name> (plain JSON, or gzip when the name ends in .gz).
func Read(t testing.TB, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(Dir(), name))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(name) == ".gz" {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if raw, err = io.ReadAll(zr); err != nil {
			t.Fatal(err)
		}
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}

// Diff compares two values after normalisation and returns the first
// difference as a path, or "" when they match within Tolerance.
func Diff(got, want any) string {
	g, err := Normalize(got)
	if err != nil {
		return "got: " + err.Error()
	}
	w, err := Normalize(want)
	if err != nil {
		return "want: " + err.Error()
	}
	return diff("$", g, w)
}

func diff(path string, g, w any) string {
	switch wv := w.(type) {
	case map[string]any:
		gv, ok := g.(map[string]any)
		if !ok {
			return path + ": type differs"
		}
		keys := map[string]bool{}
		for k := range wv {
			keys[k] = true
		}
		for k := range gv {
			keys[k] = true
		}
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if d := diff(path+"."+k, gv[k], wv[k]); d != "" {
				return d
			}
		}
		return ""
	case []any:
		gv, ok := g.([]any)
		if !ok || len(gv) != len(wv) {
			return fmt.Sprintf("%s: length differs (got %v, want %v)", path, g, w)
		}
		for i := range wv {
			if d := diff(fmt.Sprintf("%s[%d]", path, i), gv[i], wv[i]); d != "" {
				return d
			}
		}
		return ""
	case json.Number:
		gn, ok := g.(json.Number)
		if !ok {
			return fmt.Sprintf("%s: got %v, want %v", path, g, w)
		}
		gi, gerr := gn.Int64()
		wi, werr := wv.Int64()
		if gerr == nil && werr == nil {
			if gi != wi {
				return fmt.Sprintf("%s: got %v, want %v", path, g, w)
			}
			return ""
		}
		gf, _ := gn.Float64()
		wf, _ := wv.Float64()
		if math.Abs(gf-wf) > Tolerance {
			return fmt.Sprintf("%s: got %v, want %v", path, g, w)
		}
		return ""
	}
	if fmt.Sprint(g) != fmt.Sprint(w) {
		return fmt.Sprintf("%s: got %v, want %v", path, g, w)
	}
	return ""
}

// Check fails the test when got differs from want.
func Check(t testing.TB, label string, got, want any) {
	t.Helper()
	if d := Diff(got, want); d != "" {
		t.Fatalf("%s: %s", label, d)
	}
}

// Write stores v as <Dir>/<name> (gzip when the name ends in .gz). It is used
// only by the one-off generators that ran before the Go formulas were deleted.
func Write(name string, v any) error {
	n, err := Normalize(v)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if filepath.Ext(name) == ".gz" {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		zw.Write(raw)
		zw.Close()
		raw = buf.Bytes()
	} else {
		raw = append(raw, '\n')
	}
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(Dir(), name), raw, 0o644)
}
