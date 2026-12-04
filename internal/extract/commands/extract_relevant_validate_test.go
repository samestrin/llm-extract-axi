package commands

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// priceInvalid is JSON that breaks priceSchema: the price is a string.
const priceInvalid = `{"price":"three"}`

// priceValidationError is the validator's own message for priceInvalid, so a
// test can look for it without restating its wording.
func priceValidationError(t *testing.T) string {
	t.Helper()
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(priceSchema), &s); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal([]byte(priceInvalid), &v); err != nil {
		t.Fatal(err)
	}
	err = rs.Validate(v)
	if err == nil {
		t.Fatal("priceInvalid validates against priceSchema")
	}
	return err.Error()
}

// promptBytes is what bytes_sent counts for one request.
func promptBytes(req schemaRequest) int64 {
	return int64(len(req.message("system")) + len(req.message("user")))
}

// Defends the happy path: an answer that validates the first time is
// returned after one call, with no retry.
func TestSchemaValidFirstTryMakesOneCall(t *testing.T) {
	m := newSchemaModel(t, `{"price":3}`)
	file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if n := len(m.sent()); n != 1 {
		t.Fatalf("%d requests, want 1: a valid answer is not retried", n)
	}
	got := schemaRunResult(t, out)
	if got.ModelCalls == nil || *got.ModelCalls != 1 {
		t.Errorf("model_calls = %v, want 1", got.ModelCalls)
	}
	if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != `{"price":3}` {
		t.Errorf("extracted_parts = %q, want the valid answer", got.ExtractedParts)
	}
	if got.InvalidOutput != "" {
		t.Errorf("invalid_output = %q on a valid answer", got.InvalidOutput)
	}
}

// fencedValid is a valid answer as real models send it: wrapped in a
// code fence despite the prompt's "no code fences".
const fencedValid = "```json\n{\"price\": 3}\n```"

// Defends the fence tolerance: a valid answer wrapped in one surrounding
// code fence is unwrapped before it is validated, so it validates on the
// first try with one model call, and the unwrapped JSON is what the run
// returns, never the fence.
func TestFencedValidAnswerValidatesOnTheFirstTry(t *testing.T) {
	fenced := []string{
		fencedValid,
		"```\n{\"price\": 3}\n```",
		"```JSON\n{\"price\": 3}\n```",
		"\n```json\n{\"price\": 3}\n```\n",
	}
	for _, answer := range fenced {
		t.Run(answer, func(t *testing.T) {
			m := newSchemaModel(t, answer)
			file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")

			code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if n := len(m.sent()); n != 1 {
				t.Fatalf("%d requests, want 1: a fenced valid answer is not retried", n)
			}
			got := schemaRunResult(t, out)
			if got.ModelCalls == nil || *got.ModelCalls != 1 {
				t.Errorf("model_calls = %v, want 1", got.ModelCalls)
			}
			if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != `{"price": 3}` {
				t.Errorf("extracted_parts = %q, want the answer without its fence", got.ExtractedParts)
			}
			if got.InvalidOutput != "" {
				t.Errorf("invalid_output = %q on a valid answer", got.InvalidOutput)
			}
		})
	}
}

// Defends "one surrounding fence": the fence is stripped and the answer
// inside still has to validate. A fence wrapping another fence, or one
// with no closing line, is left as it is, so those answers stay invalid
// and fail the run after the one retry, with what the model said in
// invalid_output.
func TestFenceStripStillFailsInvalidAnswers(t *testing.T) {
	cases := []struct {
		name, answer, wantInvalidOutput string
	}{
		// The fence is removed and the price is still a string.
		{"fenced invalid", "```json\n" + priceInvalid + "\n```", priceInvalid},
		// One strip leaves the inner fence, which is not JSON.
		{"fence wrapping a fence", "```\n```json\n{\"price\":3}\n```", "```json\n{\"price\":3}"},
		// No closing fence line, so nothing is stripped.
		{"unclosed fence", "```json\n{\"price\":3}", "```json\n{\"price\":3}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newSchemaModel(t, tc.answer)
			file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")

			code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
			if code != 1 {
				t.Fatalf("exit %d, want 1:\n%s", code, out)
			}
			if n := len(m.sent()); n != 2 {
				t.Fatalf("%d requests, want 2: one retry, no more", n)
			}
			got := schemaRunResult(t, out)
			if got.InvalidOutput != tc.wantInvalidOutput {
				t.Errorf("invalid_output = %q, want %q", got.InvalidOutput, tc.wantInvalidOutput)
			}
			if len(got.ExtractedParts) != 0 {
				t.Errorf("extracted_parts = %q: an invalid answer was returned as data", got.ExtractedParts)
			}
		})
	}
}

// Defends the one retry: an answer that breaks the schema is asked for again
// once, with the validation errors in the prompt, and the valid second answer
// is what the run returns. Both calls are counted.
func TestSchemaInvalidThenValidRetriesOnceWithTheErrors(t *testing.T) {
	m := newSchemaModel(t, "")
	m.respond = func(req schemaRequest) string {
		if strings.Contains(req.message("user"), relevantSchemaRetryLead) {
			return `{"price":3}`
		}
		return priceInvalid
	}
	file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	sent := m.sent()
	if len(sent) != 2 {
		t.Fatalf("%d requests, want 2 (answer, retry)", len(sent))
	}
	retry := sent[1].message("user")
	if !strings.Contains(retry, priceValidationError(t)) {
		t.Errorf("the retry prompt does not carry the validation error %q:\n%s", priceValidationError(t), retry)
	}
	if !strings.HasPrefix(retry, sent[0].message("user")) {
		t.Errorf("the retry prompt does not repeat the first prompt, content and schema included")
	}
	assertSchemaRequest(t, sent[1], priceSchema)
	got := schemaRunResult(t, out)
	if got.ModelCalls == nil || *got.ModelCalls != 2 {
		t.Errorf("model_calls = %v, want 2: the retry is a model call", got.ModelCalls)
	}
	if want := promptBytes(sent[0]) + promptBytes(sent[1]); got.BytesSent == nil || *got.BytesSent != want {
		t.Errorf("bytes_sent = %v, want %d: both prompts", got.BytesSent, want)
	}
	if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != `{"price":3}` {
		t.Errorf("extracted_parts = %q, want only the valid retry answer", got.ExtractedParts)
	}
	if got.Error != "" || got.InvalidOutput != "" {
		t.Errorf("error = %q, invalid_output = %q on a run that ended valid", got.Error, got.InvalidOutput)
	}
}

// Defends "never as success": an answer still invalid after the one retry
// fails the run, exit 1, with the errors and the answer as validated in
// invalid_output and nothing in extracted_parts. Exactly two calls are made
// and counted.
func TestSchemaInvalidTwiceFailsWithInvalidOutput(t *testing.T) {
	m := newSchemaModel(t, priceInvalid)
	file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	if n := len(m.sent()); n != 2 {
		t.Fatalf("%d requests, want 2: one retry, no more", n)
	}
	got := schemaRunResult(t, out)
	if got.ModelCalls == nil || *got.ModelCalls != 2 {
		t.Errorf("model_calls = %v, want 2", got.ModelCalls)
	}
	if !strings.Contains(got.Error, priceValidationError(t)) || !strings.Contains(got.Error, "--schema") {
		t.Errorf("error = %q, want it to name --schema and the validation error %q", got.Error, priceValidationError(t))
	}
	if got.InvalidOutput != priceInvalid {
		t.Errorf("invalid_output = %q, want the answer as validated %q", got.InvalidOutput, priceInvalid)
	}
	if len(got.ExtractedParts) != 0 || got.Total != nil {
		t.Errorf("extracted_parts = %q, total = %v: an invalid answer was returned as data", got.ExtractedParts, got.Total)
	}
}

// Defends a retry call that fails: the run fails naming the retry, and the
// first, invalid answer is not returned as data.
func TestSchemaRetryCallFailureFailsTheRun(t *testing.T) {
	m := newSchemaModel(t, priceInvalid)
	m.failWhen = func(req schemaRequest) bool {
		return strings.Contains(req.message("user"), relevantSchemaRetryLead)
	}
	file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	if !strings.Contains(got.Error, "retry") || !strings.Contains(got.Error, "500") {
		t.Errorf("error = %q, want it to name the failed retry and its 500", got.Error)
	}
	if len(got.ExtractedParts) != 0 {
		t.Errorf("extracted_parts = %q: the invalid first answer was returned as data", got.ExtractedParts)
	}
}

// Defends an answer that is not JSON at all, such as prose or NONE: it is
// invalid too, retried with a message saying so, never read as "nothing
// relevant".
func TestSchemaNotJSONAnswerIsRetried(t *testing.T) {
	for _, first := range []string{"The price is 3 dollars.", "NONE", "", `{"price":3} trailing`} {
		t.Run(first, func(t *testing.T) {
			m := newSchemaModel(t, "")
			m.respond = func(req schemaRequest) string {
				if strings.Contains(req.message("user"), relevantSchemaRetryLead) {
					return `{"price":3}`
				}
				return first
			}
			file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")

			code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			sent := m.sent()
			if len(sent) != 2 {
				t.Fatalf("%d requests, want 2", len(sent))
			}
			if !strings.Contains(sent[1].message("user"), "not JSON") {
				t.Errorf("the retry prompt does not say the answer was not JSON:\n%s", sent[1].message("user"))
			}
			got := schemaRunResult(t, out)
			if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != `{"price":3}` {
				t.Errorf("extracted_parts = %q, want the retry's answer", got.ExtractedParts)
			}
		})
	}
}

// Defends the other formats: text, TOON and minimal output carry the invalid
// output too, so no format loses what --json carries.
func TestSchemaInvalidTwiceInEveryFormat(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"text", []string{"--plain"}, []string{"ERROR:", "INVALID OUTPUT:", priceInvalid}},
		{"toon", nil, []string{"invalid_output: ", "model_calls: 2"}},
		{"minimal", []string{"--min"}, []string{"io: ", "mc: 2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newSchemaModel(t, priceInvalid)
			file := writeTemp(t, "page.txt", "The widget costs 3 dollars.")
			args := append([]string{"extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema}, tc.args...)
			code, out, _ := runCLI(t, args...)
			if code != 1 {
				t.Fatalf("exit %d, want 1:\n%s", code, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("output does not contain %q:\n%s", w, out)
				}
			}
		})
	}
}

// Defends the prompt cap on the retry: a chunk filled to the cap, retried
// with a validation error that is longer than the cap itself, still sends a
// prompt no longer than maxRelevantPromptBytes, uncut, and the retry still
// carries the start of the errors.
func TestSchemaRetryPromptFitsTheCap(t *testing.T) {
	huge := `{"price":"` + strings.Repeat("x", 2*maxRelevantPromptBytes) + `"}`
	m := newSchemaModel(t, "")
	m.respond = func(req schemaRequest) string {
		if strings.Contains(req.message("user"), relevantSchemaRetryLead) {
			return `{"price":3}`
		}
		return huge
	}
	file := writeTemp(t, "big.txt", paragraphDoc(700)) // ~70 KB, several chunks

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	sent := m.sent()
	var retries int
	for i, req := range sent {
		user := req.message("user")
		if len(user) > maxRelevantPromptBytes {
			t.Errorf("request %d: %d-byte prompt, over the %d-byte cap", i+1, len(user), maxRelevantPromptBytes)
		}
		if strings.Contains(user, "[Content truncated due to length]") {
			t.Errorf("request %d was cut", i+1)
		}
		if strings.Contains(user, relevantSchemaRetryLead) {
			retries++
			if !strings.Contains(user, "price") {
				t.Errorf("request %d: the retry does not carry the start of the errors:\n%.500s", i+1, user)
			}
		}
	}
	if retries < 2 || retries*2 != len(sent) {
		t.Errorf("%d retries in %d requests, want one retry per chunk", retries, len(sent))
	}
	got := schemaRunResult(t, out)
	if got.Truncated != "" {
		t.Errorf("truncated = %q, want no cut", got.Truncated)
	}
}

// Defends a chunked input: a chunk whose answer stays invalid fails the run
// and is named, its answer as validated is in invalid_output, and the other
// chunks' valid answers are kept beside the error as a partial result.
func TestSchemaChunkInvalidTwiceFailsTheRun(t *testing.T) {
	m := newSchemaModel(t, "")
	m.respond = func(req schemaRequest) string {
		if strings.Contains(req.message("user"), "p000000 ") {
			return priceInvalid
		}
		return `{"price":3}`
	}
	file := writeTemp(t, "big.txt", paragraphDoc(700))

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	if !strings.Contains(got.Error, "chunk 1 of") {
		t.Errorf("error = %q, want it to name chunk 1", got.Error)
	}
	if got.InvalidOutput != priceInvalid {
		t.Errorf("invalid_output = %q, want %q", got.InvalidOutput, priceInvalid)
	}
	for _, p := range got.ExtractedParts {
		if p == priceInvalid {
			t.Errorf("the invalid answer is in extracted_parts: %q", got.ExtractedParts)
		}
	}
	if got.ModelCalls == nil || *got.ModelCalls != int64(len(m.sent())) {
		t.Errorf("model_calls = %v, want %d", got.ModelCalls, len(m.sent()))
	}
}

// Defends chunked extraction of a required field: chunk 1 has no price and
// chunk 2 has it. The required rule is nested under allOf, so only recursive
// relaxation lets chunk 1 through; the real schema still governs the prompts
// and the merged answer. Exactly two calls are needed, with no chunk retry.
func TestSchemaChunksRelaxRequiredRecursivelyAndMergeTheField(t *testing.T) {
	schema := `{"allOf":[{"type":"object","properties":{"price":{"type":"number"}},"required":["price"]}]}`
	m := newSchemaModel(t, "")
	m.respond = chunkAnswer(`{}`, `{"price":3}`)
	doc := paragraphDoc(400)
	file := writeTemp(t, "big.txt", doc)
	chunks, err := chunkContent(doc, len(relevantPromptHeader("price"))+schemaFeedbackBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 {
		t.Fatalf("%d chunks, want the fake run to have exactly 2", len(chunks))
	}

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", schema, "--json")
	if code != 0 {
		t.Fatalf("exit %d, want the chunk holding the required field to complete the merge:\n%s", code, out)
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
		t.Fatalf("extracted_parts = %q, want one merged answer", got.ExtractedParts)
	}
	assertMerged(t, got.ExtractedParts[0], `{"price":3}`)
	if got.Error != "" || got.InvalidOutput != "" {
		t.Errorf("error = %q, invalid_output = %q on a complete merge", got.Error, got.InvalidOutput)
	}
}

// Defends the real-schema check after relaxation: when no chunk supplies the
// required price, the merged empty object fails invalid_output. The chunks do
// not each retry a field that another chunk could have supplied.
func TestSchemaChunksStillFailAnIncompleteMerge(t *testing.T) {
	m := newSchemaModel(t, `{}`)
	file := writeTemp(t, "big.txt", paragraphDoc(400))

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1 for a merge without the required price:\n%s", code, out)
	}
	if n := len(m.sent()); n != 2 {
		t.Fatalf("%d requests, want one for each chunk and no per-chunk retry", n)
	}
	got := schemaRunResult(t, out)
	if got.InvalidOutput != `{}` || !strings.Contains(got.Error, "merged answer") {
		t.Errorf("error = %q, invalid_output = %q; want the merged empty object to fail", got.Error, got.InvalidOutput)
	}
	// A failed merge keeps the chunks' own valid answers as partial output;
	// the invalid merged object belongs only in invalid_output.
	if len(got.ExtractedParts) != 2 || got.ExtractedParts[0] != `{}` || got.ExtractedParts[1] != `{}` {
		t.Errorf("extracted_parts = %q, want the two chunk answers kept as partial output", got.ExtractedParts)
	}
}

// Defends the one-chunk boundary: relaxation never applies to a whole input
// in one chunk, so a missing required field still gets its one retry and fails
// when the retry also omits it.
func TestSchemaOneChunkKeepsRequiredAndItsRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
		args []string
	}{
		{name: "whole input", doc: "There is no price here."},
		// A capped read has no multi-chunk merge to apply the real schema
		// later, so its one answer must not use the relaxed validator.
		{name: "capped read of a larger input", doc: paragraphDoc(400), args: []string{"--max-chunks", "1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newSchemaModel(t, `{}`)
			file := writeTemp(t, "page.txt", tc.doc)

			args := append([]string{"extract-relevant", "--path", file, "--context", "price", "--schema", priceSchema, "--json"}, tc.args...)
			code, out, _ := runCLI(t, args...)
			if code != 1 {
				t.Fatalf("exit %d, want 1:\n%s", code, out)
			}
			if n := len(m.sent()); n != 2 {
				t.Fatalf("%d requests, want the original call and one retry", n)
			}
			got := schemaRunResult(t, out)
			if got.InvalidOutput != `{}` || strings.Contains(got.Error, "merged answer") {
				t.Errorf("error = %q, invalid_output = %q; want a one-chunk validation failure", got.Error, got.InvalidOutput)
			}
		})
	}
}

// Defends schema-aware relaxation: properties named "required" and "enum"
// are schemas, not the keywords their names resemble. The root required rule
// is relaxed, but both property schemas still enforce their types.
func TestRelaxedSchemaKeepsPropertiesNamedLikeKeywords(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"required":{"type":"string"},"enum":{"type":"integer"}},"required":["required","enum"]}`)
	resolved, err := resolveRelaxedSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	if problem := answerProblemAgainst(`{}`, resolved); problem != "" {
		t.Errorf("empty object did not validate after required was relaxed: %s", problem)
	}
	for _, answer := range []string{`{"required":1}`, `{"enum":"not an integer"}`} {
		if problem := answerProblemAgainst(answer, resolved); problem == "" {
			t.Errorf("%s validated; a property named like a schema keyword lost its type check", answer)
		}
	}
	if problem := answerProblemAgainst(`{"required":"present","enum":1}`, resolved); problem != "" {
		t.Errorf("valid keyword-named properties did not validate: %s", problem)
	}
}
