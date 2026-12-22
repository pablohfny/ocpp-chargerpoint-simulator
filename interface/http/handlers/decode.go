package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"EV-Client-Simulator/app/domain/entities"
)

type strictKey struct{}

// Strict makes the handlers below reject unknown fields and malformed bodies.
// The v1 API stays lenient.
func Strict(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), strictKey{}, true)))
	})
}

func isStrict(r *http.Request) bool {
	strict, _ := r.Context().Value(strictKey{}).(bool)
	return strict
}

// decodeJSON reads the request body.
func decodeJSON(r *http.Request, target any) error {
	decoder := json.NewDecoder(r.Body)
	if !isStrict(r) {
		return decoder.Decode(target)
	}
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// decodeOptional reads a body that may be absent. It returns false after
// answering a strict request whose body is invalid.
func decodeOptional(w http.ResponseWriter, r *http.Request, target any) bool {
	err := decodeJSON(r, target)
	if err == nil || errors.Is(err, io.EOF) || !isStrict(r) {
		return true
	}
	writeBodyError(w, err)
	return false
}

func writeBodyError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body is limited to 1 MiB")
		return
	}
	writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request body")
}

// withinLimit answers 400 when a value is over its OCPP field length.
func withinLimit(w http.ResponseWriter, name, value string, limit int) bool {
	if !entities.TooLong(value, limit) {
		return true
	}
	writeError(w, http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("%s is limited to %d characters", name, limit))
	return false
}
