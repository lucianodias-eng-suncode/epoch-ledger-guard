// Package canon turns a JSON body into one canonical byte form, so that two
// bodies that mean the same thing always hash to the same value.
package canon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// Limits that keep hostile input from exhausting stack or memory.
const (
	MaxDepth = 64   // nesting
	MaxPath  = 1024 // bytes of one shape path
	MaxPaths = 4096 // distinct shape paths
)

// Errors returned by Parse.
var (
	ErrDuplicateKey = errors.New("duplicate object key")
	ErrTooDeep      = errors.New("JSON nested too deeply")
	ErrNotUTF8      = errors.New("body is not valid UTF-8")
	ErrTooComplex   = errors.New("JSON has too many fields or field names that are too long")
	// ErrReplacement covers unpaired \uD800-style escapes, which decoding would
	// silently turn into U+FFFD and so change what is forwarded.
	ErrReplacement = errors.New("body contains an invalid character (U+FFFD or an unpaired surrogate)")
)

// Doc is a parsed body: canonical bytes, their SHA-256 and the value shape.
type Doc struct {
	Canonical []byte
	Hash      string
	Shape     map[string]string // path -> JSON type, never any value
}

// Parse validates one JSON value. Numbers keep their written form, so large
// integers (money in cents, 64-bit ids) are never rounded through float64.
func Parse(body []byte) (Doc, error) {
	if !utf8.Valid(body) {
		return Doc{}, ErrNotUTF8
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var out bytes.Buffer
	shape := map[string]string{}
	if err := walk(dec, &out, shape, "$", 0); err != nil {
		return Doc{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return Doc{}, errors.New("unexpected data after the JSON value")
	}
	return Doc{Canonical: out.Bytes(), Hash: Sum(out.Bytes()), Shape: shape}, nil
}

// Sum returns the hex SHA-256 of b.
func Sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func note(shape map[string]string, path, typ string) {
	old, ok := shape[path]
	switch {
	case !ok || old == "null":
		shape[path] = typ
	case typ != "null" && !slices.Contains(strings.Split(old, "|"), typ):
		parts := append(strings.Split(old, "|"), typ)
		slices.Sort(parts)
		shape[path] = strings.Join(parts, "|")
	}
}

func walk(dec *json.Decoder, out *bytes.Buffer, shape map[string]string, path string, depth int) error {
	if depth > MaxDepth {
		return ErrTooDeep
	}
	if len(path) > MaxPath || len(shape) > MaxPaths {
		return ErrTooComplex
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			note(shape, path, "object")
			fields := map[string][]byte{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return fmt.Errorf("invalid JSON: %w", err)
				}
				key, _ := kt.(string)
				if strings.ContainsRune(key, utf8.RuneError) {
					return ErrReplacement
				}
				if _, dup := fields[key]; dup {
					return ErrDuplicateKey
				}
				var child bytes.Buffer
				// Quote the key inside the path so "a.b" and a→b stay distinct.
				q, _ := json.Marshal(key)
				if err := walk(dec, &child, shape, path+"."+string(q), depth+1); err != nil {
					return err
				}
				fields[key] = child.Bytes()
			}
			if _, err := dec.Token(); err != nil {
				return fmt.Errorf("invalid JSON: %w", err)
			}
			keys := make([]string, 0, len(fields))
			for k := range fields {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			out.WriteByte('{')
			for i, k := range keys {
				if i > 0 {
					out.WriteByte(',')
				}
				writeString(out, k)
				out.WriteByte(':')
				out.Write(fields[k])
			}
			out.WriteByte('}')
		case '[':
			note(shape, path, "array")
			out.WriteByte('[')
			elem := path + "[]" // built once: an array can hold a great many values
			for i := 0; dec.More(); i++ {
				if i > 0 {
					out.WriteByte(',')
				}
				if err := walk(dec, out, shape, elem, depth+1); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil {
				return fmt.Errorf("invalid JSON: %w", err)
			}
			out.WriteByte(']')
		}
	case string:
		if strings.ContainsRune(v, utf8.RuneError) {
			return ErrReplacement
		}
		note(shape, path, "string")
		writeString(out, v)
	case json.Number:
		note(shape, path, "number")
		out.WriteString(v.String())
	case bool:
		note(shape, path, "boolean")
		fmt.Fprintf(out, "%t", v)
	case nil:
		note(shape, path, "null")
		out.WriteString("null")
	}
	return nil
}

func writeString(out *bytes.Buffer, s string) {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // encoding a string cannot fail
	out.Truncate(out.Len() - 1)
}

// Breaking lists what would break a consumer of the approved shape: a path that
// disappeared or changed type. New paths are additive and never breaking.
func Breaking(approved, got map[string]string) []string {
	var diff []string
	for path, want := range approved {
		have, ok := got[path]
		switch {
		case !ok:
			// Elements of an empty array have no paths; that is not drift.
			if i := strings.LastIndex(path, "[]"); i >= 0 && got[path[:i]] == "array" {
				if _, any := got[path[:i]+"[]"]; !any {
					continue
				}
			}
			diff = append(diff, fmt.Sprintf("missing %s (%s)", path, want))
		case have != want && have != "null" && want != "null":
			for _, t := range strings.Split(have, "|") {
				if !slices.Contains(strings.Split(want, "|"), t) {
					diff = append(diff, fmt.Sprintf("type of %s changed from %s to %s", path, want, have))
					break
				}
			}
		}
	}
	slices.Sort(diff)
	return diff
}
