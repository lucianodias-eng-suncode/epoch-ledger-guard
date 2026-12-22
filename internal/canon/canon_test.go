package canon

import (
	"errors"
	"strings"
	"testing"
)

func TestSameMeaningSameHash(t *testing.T) {
	a, err := Parse([]byte(`{ "b": [1, {"y":2,"x":1}], "a": "\u0041<&>" }`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse([]byte(`{"a":"A<&>","b":[1,{"x":1,"y":2}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash != b.Hash || string(a.Canonical) != `{"a":"A<&>","b":[1,{"x":1,"y":2}]}` {
		t.Fatalf("%s != %s", a.Canonical, b.Canonical)
	}
}

func TestLargeNumbersAreNotRounded(t *testing.T) {
	d, err := Parse([]byte(`{"cents":9007199254740993,"e":1e400}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(d.Canonical) != `{"cents":9007199254740993,"e":1e400}` {
		t.Fatalf("got %s", d.Canonical)
	}
}

func TestHostileBodiesAreRefused(t *testing.T) {
	cases := map[string]error{
		`{"a":1,"a":2}`:      ErrDuplicateKey,
		`{"a":1,"\u0061":2}`: ErrDuplicateKey,
		strings.Repeat("[", 100) + strings.Repeat("]", 100): ErrTooDeep,
		`"\ud800"`:     ErrReplacement,
		`{"\udc00":1}`: ErrReplacement,
		"\"\xff\"":     ErrNotUTF8,
		`{"` + strings.Repeat("k", 2000) + `":{"z":1}}`: ErrTooComplex,
	}
	for body, want := range cases {
		if _, err := Parse([]byte(body)); !errors.Is(err, want) {
			t.Errorf("%.40q: got %v, want %v", body, err, want)
		}
	}
	for _, body := range []string{``, `{`, `{} {}`, `{"a":}`, `[1,]`, `nul`, `1 2`} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%q was accepted", body)
		}
	}
}

func TestBreaking(t *testing.T) {
	shape := func(s string) map[string]string {
		d, err := Parse([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return d.Shape
	}
	base := shape(`{"id":1,"items":[{"sku":"a"}],"note":null}`)
	for body, breaks := range map[string]bool{
		`{"id":2,"items":[{"sku":"b"}],"note":"x"}`:         false,
		`{"id":2,"items":[],"note":null}`:                   false,
		`{"id":2,"items":[{"sku":"b","n":1}],"note":""}`:    false,
		`{"id":"2","items":[{"sku":"b"}],"note":null}`:      true,
		`{"items":[{"sku":"b"}],"note":null}`:               true,
		`{"id":1,"items":[{}],"note":null}`:                 true,
		`{"id":1,"items":{},"note":null}`:                   true,
		`{"id":1,"items":[{"sku":"a"},{"sku":1}],"note":0}`: true,
	} {
		if got := Breaking(base, shape(body)); (len(got) > 0) != breaks {
			t.Errorf("%s: %v", body, got)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{`{"a":[1,2,{"b":null}]}`, `"x"`, `-0.5e+9`, `[[[]]]`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		d, err := Parse(body)
		if err != nil {
			return
		}
		again, err := Parse(d.Canonical)
		if err != nil || again.Hash != d.Hash {
			t.Fatalf("canonical form is not stable: %q -> %q (%v)", body, d.Canonical, err)
		}
	})
}
