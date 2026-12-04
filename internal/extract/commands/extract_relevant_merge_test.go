package commands

import (
	"encoding/json"
	"strings"
	"testing"
)

// mergeOf merges parts and fails the test on an error.
func mergeOf(t *testing.T, parts ...string) (string, []schemaConflict) {
	t.Helper()
	merged, conflicts, dropped := mergeUnder(t, "", parts...)
	if len(dropped) != 0 {
		t.Fatalf("mergeSchemaParts(%q) dropped %+v with no schema", parts, dropped)
	}
	return merged, conflicts
}

// mergeUnder merges parts under schema and fails the test on an error.
func mergeUnder(t *testing.T, schema string, parts ...string) (string, []schemaConflict, []droppedItems) {
	t.Helper()
	merged, conflicts, dropped, err := mergeSchemaParts(parts, json.RawMessage(schema))
	if err != nil {
		t.Fatalf("mergeSchemaParts(%q): %v", parts, err)
	}
	return merged, conflicts, dropped
}

// assertMerged checks merged holds the JSON value want.
func assertMerged(t *testing.T, merged, want string) {
	t.Helper()
	if !sameJSON(t, []byte(merged), []byte(want)) {
		t.Errorf("merged = %s, want %s", merged, want)
	}
}

// Defends the array rule: an array property is the chunks' arrays joined in
// chunk order, so no chunk's items are dropped or reordered.
func TestSchemaMergeConcatenatesArraysInOrder(t *testing.T) {
	merged, conflicts := mergeOf(t, `{"names":["a","b"]}`, `{"names":[]}`, `{"names":["c"]}`, `{"names":["a"]}`)
	assertMerged(t, merged, `{"names":["a","b","c","a"]}`)
	if len(conflicts) != 0 {
		t.Errorf("conflicts = %+v, want none: arrays are joined, not compared", conflicts)
	}
}

// Defends the scalar rule: a scalar takes the first non-null value, so a
// chunk that found nothing (null, or the property left out) never wipes a
// value another chunk found.
func TestSchemaMergeScalarTakesTheFirstNonNull(t *testing.T) {
	merged, conflicts := mergeOf(t, `{"price":null}`, `{}`, `{"price":3}`, `{"price":3}`)
	assertMerged(t, merged, `{"price":3}`)
	if len(conflicts) != 0 {
		t.Errorf("conflicts = %+v, want none: the later value is the same", conflicts)
	}
}

// Defends the nested-object rule: a nested object is a value as a whole,
// taken from the first chunk that has one, not merged field by field. The
// same object with its keys in another order is the same value.
func TestSchemaMergeNestedObjectIsTakenWhole(t *testing.T) {
	merged, conflicts := mergeOf(t, `{"seller":null}`, `{"seller":{"name":"Acme","city":"Oslo"}}`, `{"seller":{"city":"Oslo","name":"Acme"}}`)
	assertMerged(t, merged, `{"seller":{"name":"Acme","city":"Oslo"}}`)
	if len(conflicts) != 0 {
		t.Errorf("conflicts = %+v, want none: key order does not make a value differ", conflicts)
	}
}

// Defends the empty cases: a property every chunk left null stays null, and
// one no chunk gave stays out, so the merge invents nothing.
func TestSchemaMergeKeepsNullAndAbsent(t *testing.T) {
	merged, _ := mergeOf(t, `{"price":null}`, `{"price":null,"note":null}`)
	assertMerged(t, merged, `{"price":null,"note":null}`)
	if strings.Contains(merged, "names") {
		t.Errorf("merged = %s, has a property no chunk gave", merged)
	}
}

// Defends the conflict rule: a later non-null value that differs from the
// one kept is listed with its chunk, never dropped silently. Each differing
// value is listed; one equal to the kept value is not.
func TestSchemaMergeListsDifferingValuesAsConflicts(t *testing.T) {
	merged, conflicts := mergeOf(t,
		`{"price":3,"seller":{"name":"Acme"}}`,
		`{"price":4,"seller":{"name":"Acme"}}`,
		`{"price":3,"seller":{"name":"Bolt"}}`,
		`{"price":5}`,
	)
	assertMerged(t, merged, `{"price":3,"seller":{"name":"Acme"}}`)
	got, _ := json.Marshal(conflicts)
	want := `[{"property":"price","kept":3,"kept_chunk":1,"others":[{"chunk":2,"value":4},{"chunk":4,"value":5}]},` +
		`{"property":"seller","kept":{"name":"Acme"},"kept_chunk":1,"others":[{"chunk":3,"value":{"name":"Bolt"}}]}]`
	if !sameJSON(t, got, []byte(want)) {
		t.Errorf("conflicts = %s, want %s", got, want)
	}
}

// Defends exact comparison: two integers a float64 cannot tell apart are
// still different values, so their conflict is listed, not hidden.
func TestSchemaMergeComparesLargeNumbersExactly(t *testing.T) {
	merged, conflicts := mergeOf(t, `{"id":9007199254740993}`, `{"id":9007199254740992}`)
	assertMerged(t, merged, `{"id":9007199254740993}`)
	if !strings.Contains(merged, "9007199254740993") {
		t.Errorf("merged = %s, want the id as written", merged)
	}
	if len(conflicts) != 1 {
		t.Errorf("conflicts = %+v, want the differing id listed", conflicts)
	}
}

// Defends the boundary duplicate: the chunks of a chunked input overlap by
// ~200 bytes, so an array item at the boundary can be extracted by both
// chunks, and the merge keeps both — `["a"]` then `["a","b"]` joins to
// `["a","a","b"]`. The merge has no source offsets, so it cannot tell an
// overlap duplicate from a genuine repeat; dropping it would silently lose a
// real repeat, which is why keeping it is the documented behaviour unless
// the property's schema sets uniqueItems (where a repeat is invalid anyway).
func TestSchemaMergeKeepsTheOverlapDuplicate(t *testing.T) {
	merged, conflicts := mergeOf(t, `["a"]`, `["a","b"]`)
	assertMerged(t, merged, `["a","a","b"]`)
	if len(conflicts) != 0 {
		t.Errorf("conflicts = %+v, want none: a joined array is not a conflict", conflicts)
	}
}

// Defends a property whose chunks disagree on kind: an array beside a
// scalar cannot be joined, so the first non-null is kept and the other is a
// conflict, not a concatenation of unlike values.
func TestSchemaMergeMixedKindsIsAConflict(t *testing.T) {
	merged, conflicts := mergeOf(t, `{"tag":["a"]}`, `{"tag":"b"}`)
	assertMerged(t, merged, `{"tag":["a"]}`)
	if len(conflicts) != 1 || conflicts[0].Property != "tag" || len(conflicts[0].Others) != 1 || conflicts[0].Others[0].Chunk != 2 {
		t.Errorf("conflicts = %+v, want chunk 2's tag listed", conflicts)
	}
}

// Defends a non-object answer (a schema whose root allows one): the rules
// apply to the whole answer, so an array root is joined and a scalar root
// takes the first non-null, with no property named.
func TestSchemaMergeNonObjectRootUsesTheSameRules(t *testing.T) {
	merged, _ := mergeOf(t, `["a"]`, `["b"]`)
	assertMerged(t, merged, `["a","b"]`)
	merged, _ = mergeOf(t, `null`, `null`)
	assertMerged(t, merged, `null`)
	merged, conflicts := mergeOf(t, `null`, `"x"`, `"y"`)
	assertMerged(t, merged, `"x"`)
	if len(conflicts) != 1 || conflicts[0].Property != "" || conflicts[0].KeptChunk != 2 {
		t.Errorf("conflicts = %+v, want one for the whole answer, kept from chunk 2", conflicts)
	}
}

// Defends the merge's own input check: a part that is not JSON is an
// error, never merged as if it were empty.
func TestSchemaMergeRefusesAPartThatIsNotJSON(t *testing.T) {
	if _, _, _, err := mergeSchemaParts([]string{`{"price":3}`, `not json`}, nil); err == nil {
		t.Fatal("mergeSchemaParts accepted a part that is not JSON")
	}
}

// Defends determinism: the same parts merge to the same bytes every time,
// whatever order Go walks the maps in.
func TestSchemaMergeIsDeterministic(t *testing.T) {
	parts := []string{`{"b":1,"a":[1],"c":{"x":1}}`, `{"a":[2],"b":2,"d":null}`}
	first, firstConflicts := mergeOf(t, parts...)
	for range 20 {
		again, conflicts := mergeOf(t, parts...)
		a, _ := json.Marshal(firstConflicts)
		b, _ := json.Marshal(conflicts)
		if again != first || string(a) != string(b) {
			t.Fatalf("merge differs between runs: %s %s vs %s %s", first, a, again, b)
		}
	}
}

// namesSchema allows at most three names, so a merge can break it.
const namesSchema = `{"type":"object","properties":{"names":{"type":"array","items":{"type":"string"},"maxItems":3},"price":{"type":["number","null"]}}}`

// chunkAnswer answers by the chunk the request carries: first for the chunk
// holding the document's first paragraph, rest for every other.
func chunkAnswer(first, rest string) func(req schemaRequest) string {
	return func(req schemaRequest) string {
		if strings.Contains(req.message("user"), "p000000 ") {
			return first
		}
		return rest
	}
}

// Defends the chunked run end to end: the chunks' answers are merged in
// code into one part, no text reduce call is made, and a price that differs
// between chunks is in conflicts[], not hidden, while the run succeeds.
func TestSchemaChunkedRunMergesAndReportsConflicts(t *testing.T) {
	m := newSchemaModel(t, "")
	m.respond = chunkAnswer(`{"names":["a"],"price":3}`, `{"names":["b"],"price":4}`)
	file := writeTemp(t, "big.txt", paragraphDoc(700))

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "names", "--schema", namesSchema, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	sent := m.sent()
	if len(sent) < 2 {
		t.Fatalf("%d requests, want one per chunk (2 or more)", len(sent))
	}
	for i, req := range sent {
		if strings.Contains(req.message("user"), "Extracted parts to merge") {
			t.Fatalf("request %d is a model reduce call; the --schema merge is in code", i+1)
		}
	}
	got := schemaRunResult(t, out)
	if len(got.ExtractedParts) != 1 {
		t.Fatalf("extracted_parts = %q, want the one merged answer", got.ExtractedParts)
	}
	others := strings.TrimSuffix(strings.Repeat(`"b",`, len(sent)-1), ",")
	assertMerged(t, got.ExtractedParts[0], `{"names":["a",`+others+`],"price":3}`)
	if len(got.Conflicts) != 1 || got.Conflicts[0].Property != "price" || len(got.Conflicts[0].Others) != len(sent)-1 {
		t.Fatalf("conflicts = %+v, want price with every later chunk's 4", got.Conflicts)
	}
	if !strings.Contains(got.Message, "conflict") {
		t.Errorf("message = %q, want it to point at the conflicts", got.Message)
	}
	if got.ModelCalls == nil || *got.ModelCalls != int64(len(sent)) {
		t.Errorf("model_calls = %v, want %d (no reduce call)", got.ModelCalls, len(sent))
	}

	// Every format carries the conflict: --min as cf, --plain as a line.
	_, out, _ = runCLI(t, "extract-relevant", "--path", file, "--context", "names", "--schema", namesSchema, "--json", "--min")
	var short struct {
		CF []schemaConflict `json:"cf"`
	}
	if err := json.Unmarshal([]byte(out), &short); err != nil || len(short.CF) != 1 || short.CF[0].Property != "price" {
		t.Errorf("--min cf = %+v (%v), want the price conflict:\n%s", short.CF, err, out)
	}
	// kept is the JSON value 3, not a byte array: the minimal renderer once
	// walked json.RawMessage as []byte and printed [51].
	if len(short.CF) == 1 && string(short.CF[0].Kept) != "3" {
		t.Errorf("--min cf kept = %s, want the JSON value 3:\n%s", short.CF[0].Kept, out)
	}
	_, out, _ = runCLI(t, "extract-relevant", "--path", file, "--context", "names", "--schema", namesSchema, "--plain")
	if !strings.Contains(out, "CONFLICT: price: kept 3 (chunk 1); also 4 (chunk 2), 4 (chunk 3)") {
		t.Errorf("--plain does not list the conflict:\n%s", out)
	}
}

// Defends the second validation: chunks that each fit maxItems can join to
// an array that breaks it, and that merged answer is a failure, exit 1,
// with the merged answer in invalid_output, never returned as data.
func TestSchemaMergeThatBreaksMaxItemsFails(t *testing.T) {
	m := newSchemaModel(t, "")
	m.respond = chunkAnswer(`{"names":["a","b"]}`, `{"names":["c","d"]}`)
	file := writeTemp(t, "big.txt", paragraphDoc(700))

	for _, format := range [][]string{{"--json"}, {"--json", "--min"}, {"--plain"}, {}} {
		code, out, _ := runCLI(t, append([]string{"extract-relevant", "--path", file, "--context", "names", "--schema", namesSchema}, format...)...)
		if code != 1 {
			t.Fatalf("%v: exit %d, want 1:\n%s", format, code, out)
		}
		if len(format) == 0 || format[0] == "--plain" {
			want := "INVALID OUTPUT: {\"names\":[\"a\",\"b\",\"c\",\"d\""
			if len(format) == 0 {
				want = `invalid_output: "{\"names\":[\"a\",\"b\",\"c\",\"d\"`
			}
			if !strings.Contains(out, want) || !strings.Contains(out, "merged answer") {
				t.Errorf("%v output does not carry the merged invalid output %s:\n%s", format, want, out)
			}
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("%v: not JSON: %v\n%s", format, err, out)
		}
		errKey, ioKey := "error", "invalid_output"
		if len(format) == 2 {
			errKey, ioKey = "e", "io"
		}
		if e, _ := got[errKey].(string); !strings.Contains(e, "merged") {
			t.Errorf("%v: %s = %q, want it to say the merged answer failed", format, errKey, e)
		}
		raw, _ := got[ioKey].(string)
		var invalid struct{ Names []string }
		if err := json.Unmarshal([]byte(raw), &invalid); err != nil || len(invalid.Names) <= 3 || invalid.Names[0] != "a" {
			t.Errorf("%v: %s = %q, want the merged answer with more than 3 names", format, ioKey, raw)
		}
		if _, ok := got["total"]; ok {
			t.Errorf("%v: a failed merge reports a total, as a success would", format)
		}
	}
}

// schemaChunksFor is the chunking a --schema run uses for content under
// schema and contextText: the header carries the schema and leaves room for
// the retry's feedback. schema must be compact, as the run sends it.
func schemaChunksFor(t *testing.T, content, contextText, schema string) []string {
	t.Helper()
	previous := relevantSchema
	relevantSchema = json.RawMessage(schema)
	defer func() { relevantSchema = previous }()
	chunks, err := chunkContent(content, len(relevantPromptHeader(contextText))+schemaFeedbackBytes)
	if err != nil {
		t.Fatal(err)
	}
	return chunks
}

// overlapParagraph is the id of the last paragraph of chunks[0] that chunks[1]
// also holds: one paragraph inside the overlap.
func overlapParagraph(t *testing.T, chunks []string) string {
	t.Helper()
	if len(chunks) != 2 {
		t.Fatalf("%d chunks, want the fake run to have exactly 2", len(chunks))
	}
	paragraphs := strings.Split(strings.TrimSpace(chunks[0]), "\n\n")
	for i := len(paragraphs) - 1; i >= 0; i-- {
		id, _, _ := strings.Cut(paragraphs[i], " ")
		if strings.Contains(chunks[1], id+" ") {
			return id
		}
	}
	t.Fatal("the two chunks share no whole paragraph")
	return ""
}

// uniqueNamesSchema forbids a repeated name, so a merge that keeps an
// overlap duplicate breaks it.
const uniqueNamesSchema = `{"type":"object","properties":{"names":{"type":"array","items":{"type":"string"},"uniqueItems":true}}}`

// Defends row 8fd73ed11fdd4014: chunks overlap, so an item in the overlap is
// extracted by both chunks and the array join keeps it twice. Under
// uniqueItems that merged answer fails validation and a correct extraction
// exits 1. The run must succeed with the item once.
func TestSchemaChunkedRunUniqueItemsKeepsAnOverlapItemOnce(t *testing.T) {
	doc := paragraphDoc(400)
	item := overlapParagraph(t, schemaChunksFor(t, doc, "names", uniqueNamesSchema))
	m := newSchemaModel(t, "")
	m.respond = func(req schemaRequest) string {
		if strings.Contains(req.message("user"), item+" ") {
			return `{"names":["` + item + `"]}`
		}
		return `{"names":[]}`
	}
	file := writeTemp(t, "big.txt", doc)

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "names", "--schema", uniqueNamesSchema, "--json")
	sent := m.sent()
	if len(sent) != 2 {
		t.Fatalf("%d requests, want one for each of two chunks", len(sent))
	}
	for i, req := range sent {
		if !strings.Contains(req.message("user"), item+" ") {
			t.Fatalf("request %d does not hold %s; the item is not in the overlap", i+1, item)
		}
	}
	if code != 0 {
		t.Fatalf("exit %d, want the overlap duplicate not to fail a correct extraction:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	if len(got.ExtractedParts) != 1 {
		t.Fatalf("extracted_parts = %q, want the one merged answer", got.ExtractedParts)
	}
	assertMerged(t, got.ExtractedParts[0], `{"names":["`+item+`"]}`)
	if got.Error != "" || got.InvalidOutput != "" {
		t.Errorf("error = %q, invalid_output = %q on a valid merge", got.Error, got.InvalidOutput)
	}
	// The merge changed the answer, so it says so: never silently.
	if !strings.Contains(got.Message, "dropped") || !strings.Contains(got.Message, "names (1)") {
		t.Errorf("message = %q, want it to name names and the 1 item dropped", got.Message)
	}
	if len(got.Conflicts) != 0 {
		t.Errorf("conflicts = %+v, want none: a dropped duplicate is not a conflict", got.Conflicts)
	}
}

// Defends the relaxed per-chunk check, and is the evidence that closes row
// 1d6f8cbc971e46e7: a chunk is validated against the schema with required
// dropped, not the whole schema, so a required non-nullable field only one
// chunk holds does not fail the other chunk. The merged answer still meets
// the whole schema. Re-tightening the per-chunk check turns this red.
func TestSchemaChunkedRunRequiredFieldInOneChunkSucceeds(t *testing.T) {
	const schema = `{"type":"object","properties":{"seller":{"type":"string"}},"required":["seller"]}`
	doc := paragraphDoc(400)
	if n := len(schemaChunksFor(t, doc, "seller", schema)); n != 2 {
		t.Fatalf("%d chunks, want the fake run to have exactly 2", n)
	}
	m := newSchemaModel(t, "")
	m.respond = chunkAnswer(`{}`, `{"seller":"Acme"}`)
	file := writeTemp(t, "big.txt", doc)

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "seller", "--schema", schema, "--json")
	if code != 0 {
		t.Fatalf("exit %d, want the chunk without seller to pass its relaxed check:\n%s", code, out)
	}
	sent := m.sent()
	if len(sent) != 2 {
		t.Fatalf("%d requests, want one for each of two chunks and no retry", len(sent))
	}
	for _, req := range sent {
		assertSchemaRequest(t, req, schema)
	}
	got := schemaRunResult(t, out)
	if len(got.ExtractedParts) != 1 {
		t.Fatalf("extracted_parts = %q, want the one merged answer", got.ExtractedParts)
	}
	assertMerged(t, got.ExtractedParts[0], `{"seller":"Acme"}`)
	if got.Error != "" || got.InvalidOutput != "" {
		t.Errorf("error = %q, invalid_output = %q on a complete merge", got.Error, got.InvalidOutput)
	}
}

// uniqueTagsSchema sets uniqueItems on names and people but not on tags, and
// sets it false on ids.
const uniqueTagsSchema = `{"type":"object","properties":{` +
	`"names":{"type":"array","uniqueItems":true},` +
	`"people":{"type":"array","uniqueItems":true},` +
	`"tags":{"type":"array"},` +
	`"ids":{"type":"array","uniqueItems":false}}}`

// Defends the uniqueItems dedupe: an item equal to one an earlier chunk gave
// is dropped, so an overlap duplicate cannot fail a correct extraction, and
// every drop is counted for the note. Items stay in chunk order.
func TestSchemaMergeDropsAnEarlierChunksItemUnderUniqueItems(t *testing.T) {
	merged, conflicts, dropped := mergeUnder(t, uniqueTagsSchema,
		`{"names":["a","b"]}`, `{"names":["b","c"]}`, `{"names":["c","a","d"]}`)
	assertMerged(t, merged, `{"names":["a","b","c","d"]}`)
	if len(conflicts) != 0 {
		t.Errorf("conflicts = %+v, want none: a dropped duplicate is not a conflict", conflicts)
	}
	if len(dropped) != 1 || dropped[0] != (droppedItems{property: "names", count: 3}) {
		t.Errorf("dropped = %+v, want names with 3", dropped)
	}
}

// Defends the scope of the dedupe: a property whose schema does not set
// uniqueItems true keeps every item, a real repeat included, and nothing is
// reported dropped.
func TestSchemaMergeKeepsEqualItemsWithoutUniqueItems(t *testing.T) {
	merged, _, dropped := mergeUnder(t, uniqueTagsSchema,
		`{"tags":["a"],"ids":[1],"other":["x"]}`, `{"tags":["a"],"ids":[1],"other":["x"]}`)
	assertMerged(t, merged, `{"tags":["a","a"],"ids":[1,1],"other":["x","x"]}`)
	if len(dropped) != 0 {
		t.Errorf("dropped = %+v, want none without uniqueItems", dropped)
	}
	// A schema that is not an object of properties dedupes nothing.
	for _, schema := range []string{`true`, `{"properties":{"tags":true}}`, `{"properties":{"tags":{"uniqueItems":"yes"}}}`} {
		merged, _, dropped = mergeUnder(t, schema, `{"tags":["a"]}`, `{"tags":["a"]}`)
		assertMerged(t, merged, `{"tags":["a","a"]}`)
		if len(dropped) != 0 {
			t.Errorf("schema %s: dropped = %+v, want none", schema, dropped)
		}
	}
}

// Defends equality as uniqueItems judges it: two objects that differ only
// in key order and spacing are the same item and the later one is dropped,
// while two integers a float64 cannot tell apart are different and both kept.
func TestSchemaMergeUniqueItemsComparesDecoded(t *testing.T) {
	merged, _, dropped := mergeUnder(t, uniqueTagsSchema,
		`{"people":[{"name":"A","city":"Oslo"}],"names":[9007199254740993]}`,
		`{"people":[ { "city" : "Oslo", "name" : "A" } ],"names":[9007199254740992]}`)
	assertMerged(t, merged, `{"people":[{"name":"A","city":"Oslo"}],"names":[9007199254740993,9007199254740992]}`)
	if len(dropped) != 1 || dropped[0] != (droppedItems{property: "people", count: 1}) {
		t.Errorf("dropped = %+v, want people with 1", dropped)
	}
}

// Defends the earlier-chunk rule: a repeat inside one chunk's answer is the
// model's own, not an overlap duplicate, so the merge keeps it and the
// validation reports it.
func TestSchemaMergeKeepsARepeatWithinOneChunk(t *testing.T) {
	merged, _, dropped := mergeUnder(t, uniqueTagsSchema, `{"names":["a","a"]}`, `{"names":["b"]}`)
	assertMerged(t, merged, `{"names":["a","a","b"]}`)
	if len(dropped) != 0 {
		t.Errorf("dropped = %+v, want none: both repeats came from chunk 1", dropped)
	}
}

// Defends the note: it names each property and its dropped count, and when
// there are conflicts too it carries both, so neither hides the other.
func TestSchemaMergeNoteNamesDropsAndConflicts(t *testing.T) {
	if note := schemaMergeNote(nil, nil); note != "" {
		t.Errorf("note = %q, want none when the merge changed nothing", note)
	}
	note := schemaMergeNote(nil, []droppedItems{{"names", 2}, {"people", 1}})
	if !strings.Contains(note, "uniqueItems") || !strings.Contains(note, "names (2), people (1)") || strings.Contains(note, "conflict") {
		t.Errorf("note = %q, want names (2) and people (1) dropped under uniqueItems", note)
	}
	note = schemaMergeNote([]schemaConflict{{Property: "price"}}, []droppedItems{{"names", 2}})
	if !strings.Contains(note, "names (2)") || !strings.Contains(note, "1 properties had conflicting values") {
		t.Errorf("note = %q, want both the drop and the conflict", note)
	}
}

// Defends the failure path: a merge that still breaks the schema after the
// dedupe shows the deduped answer in invalid_output, so its error says what
// was dropped; otherwise the answer shown differs from the chunks' answers
// with nothing saying why.
func TestSchemaMergeThatStillFailsNamesItsDrops(t *testing.T) {
	const schema = `{"type":"object","properties":{"names":{"type":"array","uniqueItems":true,"maxItems":2}}}`
	resolved, err := resolveSchema(json.RawMessage(schema))
	if err != nil {
		t.Fatal(err)
	}
	previousSchema, previousResolved := relevantSchema, relevantResolved
	relevantSchema, relevantResolved = json.RawMessage(schema), resolved
	t.Cleanup(func() { relevantSchema, relevantResolved = previousSchema, previousResolved })

	r := chunkedRead{parts: []string{`{"names":["a","b"]}`, `{"names":["b","c"]}`}}
	mergeSchemaRead(&r)
	invalid, ok := r.err.(*invalidOutputError)
	if !ok {
		t.Fatalf("err = %v, want the merged answer to fail maxItems", r.err)
	}
	assertMerged(t, invalid.output, `{"names":["a","b","c"]}`)
	if !strings.Contains(invalid.Error(), "names (1)") {
		t.Errorf("error = %q, want it to name the item dropped from names", invalid.Error())
	}
}
