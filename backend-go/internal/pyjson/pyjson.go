// Package pyjson reads JSON as Python's json.loads does, where Go's differs.
//
// From the budget's backend-go, c6e67bc.
package pyjson

import (
	"bytes"
	"encoding/json"
	"io"
)

// Pair is one member of a JSON object.
type Pair struct {
	Key   string
	Value json.RawMessage
}

// Members are the members of a JSON object in the order they came, as Python's json.loads builds a dict: of a key
// that comes twice the last value counts, at the first one's place. ok is false when body isn't one JSON object.
func Members(body []byte) (pairs []Pair, ok bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if delim, isDelim := token.(json.Delim); err != nil || !isDelim || delim != '{' {
		return nil, false
	}
	at := map[string]int{}
	for decoder.More() {
		token, err := decoder.Token()
		key, isString := token.(string)
		if err != nil || !isString {
			return nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		if i, seen := at[key]; seen {
			pairs[i].Value = value
		} else {
			at[key] = len(pairs)
			pairs = append(pairs, Pair{key, value})
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false
	}
	return pairs, true
}
