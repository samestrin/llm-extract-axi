package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// schemaConflict is a property whose chunks gave differing non-null values:
// the merge kept the first, and the others are listed here, not hidden.
// Property is "" when the answer is not an object and the conflict is over
// the whole answer.
type schemaConflict struct {
	Property  string          `json:"property,omitempty"`
	Kept      json.RawMessage `json:"kept"`
	KeptChunk int             `json:"kept_chunk"`
	Others    []chunkValue    `json:"others"`
}

// chunkValue is one chunk's value for a property, numbered from 1.
type chunkValue struct {
	Chunk int             `json:"chunk"`
	Value json.RawMessage `json:"value"`
}

// droppedItems is a top-level property whose schema sets uniqueItems, and
// how many items the array join dropped from it because an earlier chunk
// had already given an equal item.
type droppedItems struct {
	property string
	count    int
}

// mergeSchemaParts merges the chunks' --schema answers, in chunk order, in
// code. When every non-null answer is an object it merges per top-level
// property; otherwise the whole answer is merged as one value. A value made
// of arrays only is the arrays joined in order; any other value is the first
// non-null one, and each later non-null value that differs from it is listed
// in a conflict. A property every chunk left null stays null, and one no
// chunk gave stays out. A part that is not JSON is an error.
//
// Chunks overlap, so an item in the overlap is given by two chunks. For a
// top-level property whose own schema in schema sets uniqueItems true, the
// join drops an item equal to one an earlier chunk gave, and the drops are
// returned per property so the caller can say so.
func mergeSchemaParts(parts []string, schema json.RawMessage) (string, []schemaConflict, []droppedItems, error) {
	values := make([]json.RawMessage, len(parts))
	objects := make([]map[string]json.RawMessage, len(parts))
	allObjects, anyObject := true, false
	for i, part := range parts {
		if !json.Valid([]byte(part)) {
			return "", nil, nil, fmt.Errorf("chunk %d's answer is not JSON", i+1)
		}
		values[i] = json.RawMessage(part)
		if isJSONNull(values[i]) {
			continue
		}
		if err := json.Unmarshal(values[i], &objects[i]); err != nil || objects[i] == nil {
			allObjects = false
		}
		anyObject = true
	}
	// Answers that are all null merge to null, not to an empty object.
	if !allObjects || !anyObject {
		merged, conflict, _, err := mergeValues("", values, false)
		if err != nil {
			return "", nil, nil, err
		}
		return string(merged), conflictList(conflict), nil, nil
	}
	unique := uniqueItemsProperties(schema)

	var keys []string
	seen := map[string]bool{}
	for _, obj := range objects {
		for key := range obj {
			if !seen[key] {
				seen[key] = true
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	merged := map[string]json.RawMessage{}
	var conflicts []schemaConflict
	var dropped []droppedItems
	for _, key := range keys {
		// A chunk that left the property out gives nothing, as null does.
		column := make([]json.RawMessage, len(objects))
		for i, obj := range objects {
			column[i] = obj[key]
		}
		value, conflict, drops, err := mergeValues(key, column, unique[key])
		if err != nil {
			return "", nil, nil, err
		}
		merged[key] = value
		conflicts = append(conflicts, conflictList(conflict)...)
		if drops > 0 {
			dropped = append(dropped, droppedItems{property: key, count: drops})
		}
	}
	out, err := json.Marshal(merged)
	if err != nil {
		return "", nil, nil, err
	}
	return string(out), conflicts, dropped, nil
}

// uniqueItemsProperties is the set of top-level properties whose own schema
// sets uniqueItems true. A uniqueItems reached through $ref, or nested
// deeper, is not followed; a schema of another shape sets none.
func uniqueItemsProperties(schema json.RawMessage) map[string]bool {
	var root struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &root) != nil {
		return nil
	}
	unique := map[string]bool{}
	for key, sub := range root.Properties {
		var property struct {
			UniqueItems bool `json:"uniqueItems"`
		}
		if json.Unmarshal(sub, &property) == nil && property.UniqueItems {
			unique[key] = true
		}
	}
	return unique
}

// mergeValues merges one property's values, one per chunk; a nil value is
// a chunk that did not give it. It returns null when no chunk gave a
// non-null value, and a conflict, or nil, for the differing later values.
// When unique is set, the array join drops an item equal to one an earlier
// chunk gave, and the count of dropped items is returned.
func mergeValues(property string, values []json.RawMessage, unique bool) (json.RawMessage, *schemaConflict, int, error) {
	kept, keptAt := json.RawMessage(nil), -1
	arrays := true
	for i, v := range values {
		if v == nil || isJSONNull(v) {
			continue
		}
		if keptAt < 0 {
			kept, keptAt = v, i
		}
		if first := bytes.TrimLeft(v, " \t\r\n"); len(first) == 0 || first[0] != '[' {
			arrays = false
		}
	}
	if keptAt < 0 {
		for _, v := range values {
			if v != nil {
				return json.RawMessage("null"), nil, 0, nil
			}
		}
		return nil, nil, 0, nil
	}
	if arrays {
		joined := []json.RawMessage{}
		// earlier holds the decoded items of the chunks before this one.
		var earlier, current []any
		dropped := 0
		for _, v := range values {
			if v == nil || isJSONNull(v) {
				continue
			}
			var items []json.RawMessage
			if err := json.Unmarshal(v, &items); err != nil {
				return nil, nil, 0, err
			}
			earlier, current = append(earlier, current...), nil
			for _, item := range items {
				if unique {
					// Compared decoded, as uniqueItems compares them.
					decoded, err := decodeExact(item)
					if err != nil {
						return nil, nil, 0, err
					}
					if containsValue(earlier, decoded) {
						dropped++
						continue
					}
					current = append(current, decoded)
				}
				joined = append(joined, item)
			}
		}
		out, err := json.Marshal(joined)
		return out, nil, dropped, err
	}

	keptValue, err := decodeExact(kept)
	if err != nil {
		return nil, nil, 0, err
	}
	conflict := &schemaConflict{Property: property, Kept: compactJSON(kept), KeptChunk: keptAt + 1}
	for i := keptAt + 1; i < len(values); i++ {
		v := values[i]
		if v == nil || isJSONNull(v) {
			continue
		}
		// Compared decoded, so key order and spacing do not make a value
		// differ.
		other, err := decodeExact(v)
		if err != nil {
			return nil, nil, 0, err
		}
		if !reflect.DeepEqual(keptValue, other) {
			conflict.Others = append(conflict.Others, chunkValue{Chunk: i + 1, Value: compactJSON(v)})
		}
	}
	if len(conflict.Others) == 0 {
		conflict = nil
	}
	return compactJSON(kept), conflict, 0, nil
}

// containsValue reports whether values holds one equal to v.
func containsValue(values []any, v any) bool {
	for _, have := range values {
		if reflect.DeepEqual(have, v) {
			return true
		}
	}
	return false
}

// decodeExact decodes v keeping numbers as written, so two integers too
// large for a float64 to tell apart still compare as different.
func decodeExact(v json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(v))
	dec.UseNumber()
	var out any
	err := dec.Decode(&out)
	return out, err
}

// conflictList is c as a list: empty when c is nil.
func conflictList(c *schemaConflict) []schemaConflict {
	if c == nil {
		return nil
	}
	return []schemaConflict{*c}
}

// isJSONNull reports whether v is the JSON null.
func isJSONNull(v json.RawMessage) bool {
	return string(bytes.TrimSpace(v)) == "null"
}

// compactJSON is v with its insignificant space removed; v is valid JSON.
func compactJSON(v json.RawMessage) json.RawMessage {
	var buf bytes.Buffer
	if err := json.Compact(&buf, v); err != nil {
		return v
	}
	return buf.Bytes()
}

// mergeSchemaRead merges a chunked input's --schema answers into one part
// and validates the merge again: answers that each validated can join to
// one that does not, such as arrays past maxItems. A merge that does not
// validate is an invalidOutputError, the chunks' own answers kept beside
// it. Conflicts are kept on r; they and any items dropped under
// uniqueItems are named in its reduceNote.
func mergeSchemaRead(r *chunkedRead) {
	merged, conflicts, dropped, err := mergeSchemaParts(r.parts, relevantSchema)
	if err != nil {
		r.err = fmt.Errorf("merging the %d chunk answers to --schema failed: %w", len(r.parts), err)
		return
	}
	if problem := answerProblem(merged); problem != "" {
		// invalid_output is the deduped answer, so the error says what went.
		if len(dropped) > 0 {
			problem += " (" + schemaMergeNote(nil, dropped) + ")"
		}
		r.err = &invalidOutputError{output: merged, problem: problem, merged: true}
		return
	}
	r.parts, r.conflicts = []string{merged}, conflicts
	r.reduceNote = schemaMergeNote(conflicts, dropped)
}

// schemaMergeNote says how the merge changed the chunks' answers: the items
// it dropped under uniqueItems, per property, and the conflicts. It is ""
// when the merge changed nothing a caller needs told.
func schemaMergeNote(conflicts []schemaConflict, dropped []droppedItems) string {
	var notes []string
	if len(dropped) > 0 {
		counts := make([]string, len(dropped))
		for i, d := range dropped {
			counts[i] = fmt.Sprintf("%s (%d)", d.property, d.count)
		}
		notes = append(notes, "under uniqueItems, items equal to one an earlier chunk gave were dropped: "+strings.Join(counts, ", "))
	}
	if len(conflicts) > 0 {
		notes = append(notes, fmt.Sprintf("%d properties had conflicting values: the first is kept and the others are listed in conflicts", len(conflicts)))
	}
	if len(notes) == 0 {
		return ""
	}
	return "the chunk answers to --schema were merged; " + strings.Join(notes, "; ")
}

// conflictSummary renders a conflict for the text output: `price: kept 3
// (chunk 1); also 4 (chunk 2)`.
func conflictSummary(c schemaConflict) string {
	name := c.Property
	if name == "" {
		name = "the answer"
	}
	s := fmt.Sprintf("%s: kept %s (chunk %d); also", name, c.Kept, c.KeptChunk)
	for i, o := range c.Others {
		if i > 0 {
			s += ","
		}
		s += fmt.Sprintf(" %s (chunk %d)", o.Value, o.Chunk)
	}
	return s
}
