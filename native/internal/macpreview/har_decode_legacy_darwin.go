//go:build !go1.27 || !goexperiment.jsonv2

package macpreview

import (
	"encoding/json"
	"io"
	"strings"
)

// Let encoding/json validate unknown metadata without copying the value.
type ignoredHARField struct{}

func (*ignoredHARField) UnmarshalJSON([]byte) error { return nil }

// Decode a required object field, consuming all siblings on either side.
func readHARField(dec *json.Decoder, field string, read func() error) error {
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return errInvalidHAR
	}
	found := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return errInvalidHAR
		}
		if name, _ := key.(string); strings.EqualFold(name, field) {
			if found || read() != nil {
				return errInvalidHAR
			}
			found = true
		} else if dec.Decode(&ignoredHARField{}) != nil {
			return errInvalidHAR
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || !found {
		return errInvalidHAR
	}
	return nil
}

// Use the v1 streaming decoder on Go versions without encoding/json/v2.
func decodeHARGroups(r io.Reader) (harGroups, int, error) {
	dec := json.NewDecoder(r)
	groups := make(harGroups)
	total := 0
	readEntries := func() error {
		if start, err := dec.Token(); err != nil || start != json.Delim('[') {
			return errInvalidHAR
		}
		var entry harEntry
		for dec.More() {
			entry = harEntry{}
			if dec.Decode(&entry) != nil {
				return errInvalidHAR
			}
			total++
			groups.add(entry)
		}
		if end, err := dec.Token(); err != nil || end != json.Delim(']') {
			return errInvalidHAR
		}
		return nil
	}
	err := readHARField(dec, "log", func() error { return readHARField(dec, "entries", readEntries) })
	if err != nil {
		return nil, 0, err
	}
	if _, err = dec.Token(); err != io.EOF {
		return nil, 0, errInvalidHAR
	}
	return groups, total, nil
}
