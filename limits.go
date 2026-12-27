package main

import (
	"fmt"
	"strconv"
)

// Report the first count that tripped a guard. It need not be the total
// for the project. Keep the identifier independent of the selected profile.
type limitError struct {
	ID              string
	Observed, Limit int64
	Path            string
	Line            int
}

func exceeded(id string, observed, limit int) *limitError {
	return &limitError{ID: id, Observed: int64(observed), Limit: int64(limit)}
}
func (e *limitError) at(path string, line int) *limitError {
	e.Path, e.Line = path, line
	return e
}
func (e *limitError) Unwrap() error { return tooLarge }
func (e *limitError) Error() string {
	s := fmt.Sprintf("%s [%s]: observed %d, limit %d", tooLarge, e.ID, e.Observed, e.Limit)
	if e.Path != "" {
		s += " at " + strconv.QuoteToASCII(e.Path)
	}
	if e.Line > 0 {
		s += fmt.Sprintf(":%d", e.Line)
	}
	return s
}
func sourceError(path string, err error) error {
	if e, ok := err.(*limitError); ok {
		e.Path = path
	}
	return err
}
