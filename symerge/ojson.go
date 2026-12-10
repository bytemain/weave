// Package symerge merges SiYuan .sy documents block by block. It works on the
// JSON node tree directly and treats every field it does not understand as
// opaque, so new node types and new format versions merge without changes
// here and never lose information.
package symerge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// value is a JSON value that remembers object key order, so a document is
// written back the way it was read.
type value struct {
	kind byte // 'o' object, 'a' array, 'r' raw scalar (string, number, bool, null)
	keys []string
	vals []*value // object values, parallel to keys; or array items
	raw  json.RawMessage
}

func parse(data []byte) (*value, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := readValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("symerge: trailing data")
	}
	return v, nil
}

func readValue(dec *json.Decoder) (*value, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			v := &value{kind: 'o'}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, fmt.Errorf("symerge: bad object key")
				}
				child, err := readValue(dec)
				if err != nil {
					return nil, err
				}
				v.keys = append(v.keys, k)
				v.vals = append(v.vals, child)
			}
			_, err := dec.Token()
			return v, err
		case '[':
			v := &value{kind: 'a'}
			for dec.More() {
				child, err := readValue(dec)
				if err != nil {
					return nil, err
				}
				v.vals = append(v.vals, child)
			}
			_, err := dec.Token()
			return v, err
		}
		return nil, fmt.Errorf("symerge: unexpected %v", t)
	default:
		raw, err := marshalNoEscape(tok)
		if err != nil {
			return nil, err
		}
		return &value{kind: 'r', raw: raw}, nil
	}
}

// marshalNoEscape encodes like SiYuan does: without escaping <, > and &.
func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (v *value) get(key string) *value {
	if v == nil || v.kind != 'o' {
		return nil
	}
	for i, k := range v.keys {
		if k == key {
			return v.vals[i]
		}
	}
	return nil
}

func (v *value) str() (string, bool) {
	if v == nil || v.kind != 'r' {
		return "", false
	}
	var s string
	if json.Unmarshal(v.raw, &s) != nil {
		return "", false
	}
	return s, true
}

// with returns a shallow copy of object v with key set to val, or removed
// when val is nil. Key order is kept; a new key goes last.
func (v *value) with(key string, val *value) *value {
	out := &value{kind: 'o'}
	done := false
	for i, k := range v.keys {
		if k == key {
			done = true
			if val == nil {
				continue
			}
			out.keys = append(out.keys, k)
			out.vals = append(out.vals, val)
			continue
		}
		out.keys = append(out.keys, k)
		out.vals = append(out.vals, v.vals[i])
	}
	if !done && val != nil {
		out.keys = append(out.keys, key)
		out.vals = append(out.vals, val)
	}
	return out
}

// compact writes canonical JSON without whitespace; equal values give equal
// bytes as long as their key order is equal.
func (v *value) compact(buf *bytes.Buffer) {
	switch v.kind {
	case 'r':
		buf.Write(v.raw)
	case 'a':
		buf.WriteByte('[')
		for i, c := range v.vals {
			if i > 0 {
				buf.WriteByte(',')
			}
			c.compact(buf)
		}
		buf.WriteByte(']')
	case 'o':
		buf.WriteByte('{')
		for i, c := range v.vals {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeKey(buf, v.keys[i])
			buf.WriteByte(':')
			c.compact(buf)
		}
		buf.WriteByte('}')
	}
}

// writeKey writes an object key as JSON. Plain ASCII keys, which is nearly
// all of them, need no encoder.
func writeKey(buf *bytes.Buffer, k string) {
	for i := 0; i < len(k); i++ {
		if c := k[i]; c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			enc, _ := marshalNoEscape(k)
			buf.Write(enc)
			return
		}
	}
	buf.WriteByte('"')
	buf.WriteString(k)
	buf.WriteByte('"')
}

func (v *value) String() string {
	if v == nil {
		return ""
	}
	var buf bytes.Buffer
	v.compact(&buf)
	return buf.String()
}

// render writes the document compact, or indented with the given unit.
func (v *value) render(indent string) []byte {
	var buf bytes.Buffer
	v.compact(&buf)
	if indent == "" {
		return buf.Bytes()
	}
	var out bytes.Buffer
	if err := json.Indent(&out, buf.Bytes(), "", indent); err != nil {
		return buf.Bytes()
	}
	return out.Bytes()
}
