//go:build go1.27 && goexperiment.jsonv2

package macpreview

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
)

// On toolchains with JSON v2, decode directly from the stream: the v1
// Decoder.Decode wrapper would read and parse every large body twice.
type harEntries struct {
	groups harGroups
	total  int
}

func (entries *harEntries) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '[' || entries.groups != nil {
		return errInvalidHAR
	}
	entries.groups = make(harGroups)
	var entry harEntry
	for dec.PeekKind() != ']' {
		entry = harEntry{}
		if jsonv2.UnmarshalDecode(dec, &entry) != nil {
			return errInvalidHAR
		}
		entries.groups.add(entry)
		entries.total++
	}
	_, err := dec.ReadToken()
	return err
}

func decodeHARGroups(r io.Reader) (harGroups, int, error) {
	var doc struct {
		Log struct {
			Entries harEntries `json:"entries"`
		} `json:"log"`
	}
	// Keep field matching compatible, but stop on the first error instead of
	// buffering and validating the entire document before decoding.
	if err := jsonv2.UnmarshalRead(r, &doc, json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false)); err != nil || doc.Log.Entries.groups == nil {
		return nil, 0, errInvalidHAR
	}
	return doc.Log.Entries.groups, doc.Log.Entries.total, nil
}
