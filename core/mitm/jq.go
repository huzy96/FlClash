package mitm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/itchyny/gojq"
)

// jqTimeout bounds one jq evaluation. gojq's context cancellation stops the
// program, but body size limits stay the real guard against blow-up.
const jqTimeout = 2 * time.Second

// compileJQ parses and compiles the expression once at configuration load;
// the resulting code is safe to share across goroutines.
func compileJQ(expr string) (*gojq.Code, error) {
	query, err := gojq.Parse(expr)
	if err != nil {
		return nil, err
	}
	return gojq.Compile(query)
}

// ApplyJQ runs one jq rule against a body. ok reports whether the body
// should be replaced: exactly one output replaces it, zero outputs keep it
// (Surge's empty-output behaviour), and anything else fails the action so
// the caller rolls back only this rule.
func ApplyJQ(rule *Rule, body []byte) (next []byte, ok bool, err error) {
	if rule.JQ == nil {
		return nil, false, errors.New("jq rule without a compiled program")
	}
	// The input must be one complete JSON value; empty bodies, trailing
	// content and multiple values all fail. UseNumber keeps integer
	// precision instead of widening everything to float64.
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var input any
	if err := decoder.Decode(&input); err != nil {
		return nil, false, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, false, errors.New("jq input has trailing JSON values")
	}
	ctx, cancel := context.WithTimeout(context.Background(), jqTimeout)
	defer cancel()
	iter := rule.JQ.RunWithContext(ctx, input)
	value, hasOutput := iter.Next()
	if !hasOutput {
		return body, false, nil
	}
	if iterErr, isErr := value.(error); isErr {
		return nil, false, iterErr
	}
	// A second output fails the action outright; truncating an unbounded
	// output would silently corrupt the body.
	if _, more := iter.Next(); more {
		return nil, false, errors.New("jq produced more than one output")
	}
	out, err := json.Marshal(value)
	if err != nil {
		return nil, false, err
	}
	if len(out) > DecodedBodyLimit {
		return nil, false, errors.New("jq output exceeds the body limit")
	}
	return out, true, nil
}
