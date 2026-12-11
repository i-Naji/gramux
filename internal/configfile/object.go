package configfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Object is a JSON object that keeps its members in file order, so that an
// edit leaves every member it does not touch where it was and as it was.
type Object struct {
	members []member
}

type member struct {
	key   string
	value json.RawMessage
}

// ParseObject reads one JSON object and nothing after it.
func ParseObject(raw []byte) (*Object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	o, err := decodeObject(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("there is more after the JSON object")
	}
	return o, nil
}

func decodeObject(dec *json.Decoder) (*Object, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	o := &Object{}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("not valid JSON: %w", err)
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("not valid JSON: a key is not a string")
		}
		if seen[key] {
			return nil, fmt.Errorf("the key %q appears twice", key)
		}
		seen[key] = true
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("not valid JSON: %w", err)
		}
		o.members = append(o.members, member{key, v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	return o, nil
}

// Has reports whether the object has key.
func (o *Object) Has(key string) bool {
	_, ok := o.Raw(key)
	return ok
}

// Raw returns key's value as written.
func (o *Object) Raw(key string) (json.RawMessage, bool) {
	for _, m := range o.members {
		if m.key == key {
			return m.value, true
		}
	}
	return nil, false
}

// Get decodes key's value into v; a missing key leaves v alone.
func (o *Object) Get(key string, v any) error {
	raw, ok := o.Raw(key)
	if !ok {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

// Set replaces key's value, or adds key at the end.
func (o *Object) Set(key string, v any) error {
	raw, err := marshal(v)
	if err != nil {
		return err
	}
	o.SetRaw(key, raw)
	return nil
}

// SetRaw is Set with a value already in JSON.
func (o *Object) SetRaw(key string, raw json.RawMessage) {
	for i, m := range o.members {
		if m.key == key {
			o.members[i].value = raw
			return
		}
	}
	o.members = append(o.members, member{key, raw})
}

// Delete removes key and reports whether it was there.
func (o *Object) Delete(key string) bool {
	for i, m := range o.members {
		if m.key == key {
			o.members = append(o.members[:i], o.members[i+1:]...)
			return true
		}
	}
	return false
}

// Keys are the object's keys in order.
func (o *Object) Keys() []string {
	keys := make([]string, len(o.members))
	for i, m := range o.members {
		keys[i] = m.key
	}
	return keys
}

// Objects decodes key's value as an array of objects.
func (o *Object) Objects(key string) ([]*Object, error) {
	raw, ok := o.Raw(key)
	if !ok || string(raw) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("%s: not an array", key)
	}
	out := make([]*Object, len(items))
	for i, item := range items {
		obj, err := ParseObject(item)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", key, i, err)
		}
		out[i] = obj
	}
	return out, nil
}

// SetObjects replaces key's value with an array of objects.
func (o *Object) SetObjects(key string, items []*Object) error {
	raws := make([]json.RawMessage, len(items))
	for i, item := range items {
		raw, err := item.MarshalJSON()
		if err != nil {
			return err
		}
		raws[i] = raw
	}
	return o.Set(key, raws)
}

// Child returns key's value as an object, or a new empty one when it is
// missing. A value that is not an object is an error.
func (o *Object) Child(key string) (*Object, error) {
	raw, ok := o.Raw(key)
	if !ok || string(raw) == "null" {
		return &Object{}, nil
	}
	child, err := ParseObject(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return child, nil
}

// SetChild stores an object as key's value.
func (o *Object) SetChild(key string, child *Object) error {
	raw, err := child.MarshalJSON()
	if err != nil {
		return err
	}
	o.SetRaw(key, raw)
	return nil
}

// FromValue turns a Go value into an Object, through its JSON.
func FromValue(v any) (*Object, error) {
	raw, err := marshal(v)
	if err != nil {
		return nil, err
	}
	return ParseObject(raw)
}

// MarshalJSON writes the members in order.
func (o *Object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o.members {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := marshal(m.key)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Indented is the object as a file: two-space indentation and a final
// newline.
func (o *Object) Indented() ([]byte, error) {
	raw, err := o.MarshalJSON()
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// marshal is json.Marshal without HTML escaping, so paths and names stay
// readable in the file.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
