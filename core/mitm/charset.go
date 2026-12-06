package mitm

import (
	"bytes"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/transform"
)

// TranscodeCharset reads bytes in the charset `label` names and returns UTF-8.
// It returns nil for a label no browser knows, or for bytes that are not in
// that charset unless `lossy` is set - the same contract the Dart side had
// when the engine lived in Rust.
func TranscodeCharset(data []byte, label string, lossy bool) []byte {
	enc, err := htmlindex.Get(label)
	if err != nil {
		return nil
	}
	decoded, err := decodeAll(enc.NewDecoder(), data)
	if err != nil && !lossy {
		return nil
	}
	// x/text substitutions bad input with U+FFFD without always reporting an
	// error, unlike encoding_rs' had_errors flag. An input that legitimately
	// encoded U+FFFD carries its UTF-8 bytes; any other replacement came from
	// invalid input and must be rejected unless lossy was requested.
	if !lossy && bytes.Contains(decoded, []byte("\ufffd")) &&
		!bytes.Contains(data, []byte("\xef\xbf\xbd")) {
		return nil
	}
	if utf8.Valid(decoded) {
		return decoded
	}
	return []byte(stripInvalidUTF8(decoded))
}

func decodeAll(decoder *encoding.Decoder, data []byte) ([]byte, error) {
	result, _, err := transform.Bytes(decoder, data)
	if err != nil && len(result) == 0 {
		return nil, err
	}
	// A decoder may buffer a trailing incomplete sequence; close it so those
	// bytes are reported rather than dropped silently.
	tail, closeErr := decoder.Bytes(nil)
	result = append(result, tail...)
	if err == nil {
		err = closeErr
	}
	return result, err
}

func stripInvalidUTF8(data []byte) string {
	var out bytes.Buffer
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			out.WriteRune(utf8.RuneError)
			data = data[1:]
			continue
		}
		out.WriteRune(r)
		data = data[size:]
	}
	return out.String()
}
