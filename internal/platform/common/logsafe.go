package common

// Keep cancellation and timeout detection without logging the request URL.
type requestError struct{ cause error }

func (requestError) Error() string   { return "provider request failed" }
func (e requestError) Unwrap() error { return e.cause }

func SafeRequestError(err error) error {
	if err == nil {
		return nil
	}
	return requestError{err}
}
