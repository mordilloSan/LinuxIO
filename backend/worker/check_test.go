package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRunCheck(t *testing.T) {
	old := runHostChecks
	t.Cleanup(func() { runHostChecks = old })
	runs := 0
	var fail error
	runHostChecks = func(context.Context) error {
		runs++
		return fail
	}
	if code := runCheck(t.Context(), []string{"now"}, io.Discard); code != 2 || runs != 0 {
		t.Fatalf("bad usage = %d, runs = %d", code, runs)
	}
	if code := runCLI(t.Context(), []string{"check"}, io.Discard, io.Discard); code != 0 || runs != 1 {
		t.Fatalf("check = %d, runs = %d", code, runs)
	}
	fail = errors.New("check swap: read swap devices: denied")
	var out bytes.Buffer
	if code := runCheck(t.Context(), nil, &out); code != 1 || !strings.Contains(out.String(), "check swap") {
		t.Fatalf("failed check = %d, stderr %q", code, out.String())
	}
}
