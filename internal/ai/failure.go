package ai

import (
	"errors"

	sdk "github.com/Dzarlax-AI/go-ai"
)

// Why a provider answered without a usable text. Test with errors.Is.
var (
	// ErrRefused: the model or a content filter declined.
	ErrRefused = errors.New("prompt blocked or refused")
	// ErrIncomplete matches every unfinished answer, including the two below.
	ErrIncomplete = errors.New("incomplete response: did not finish cleanly")
	// ErrTruncated: the output limit cut the answer off.
	ErrTruncated = errors.New("response truncated at the output limit")
	// ErrSchemaEnforcement: the provider could not keep to the schema.
	ErrSchemaEnforcement = errors.New("provider failed to enforce the response schema")
)

// errUnreadableAnswer: the provider answered with a body that holds no text.
var errUnreadableAnswer = errors.New("unreadable provider answer")

// httpStatusError keeps the status of the native Gemini path, never its body.
type httpStatusError struct {
	message string
	status  int
	badKey  bool
}

func (e *httpStatusError) Error() string { return e.message }

// failureError adds reasons to an error without changing its message.
type failureError struct {
	message string
	reasons []error
}

func (e *failureError) Error() string   { return e.message }
func (e *failureError) Unwrap() []error { return e.reasons }

func newFailure(message string, reasons ...error) error {
	return &failureError{message: message, reasons: reasons}
}

func incompleteFailure(res sdk.Response) error {
	reasons := []error{ErrIncomplete}
	switch {
	// Claude's stop reason; go-ai reports it as an unclassified incomplete.
	case res.FinishReason == "schema_enforcement_failed":
		reasons = append(reasons, ErrSchemaEnforcement)
	case res.IncompleteReason == sdk.IncompleteMaxOutputTokens:
		reasons = append(reasons, ErrTruncated)
	case res.IncompleteReason == sdk.IncompleteContentFilter:
		reasons = append(reasons, ErrRefused)
	}
	return newFailure(ErrIncomplete.Error(), reasons...)
}

func geminiFinishFailure(finishReason string) error {
	message := "gemini response did not finish cleanly: " + finishReason
	switch finishReason {
	case "MAX_TOKENS":
		return newFailure(message, ErrIncomplete, ErrTruncated)
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return newFailure(message, ErrRefused)
	}
	return newFailure(message, ErrIncomplete)
}
