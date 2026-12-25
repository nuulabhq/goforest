package main

import "testing"

func TestHours(t *testing.T) {
	calls := 0
	answer, err := ask(t.Context(), demoModel(), func() string {
		calls++
		return "9 to 5"
	})
	if err != nil {
		t.Fatal(err)
	}
	// A scripted reply alone cannot prove that the tool ran.
	if calls != 1 || answer != "Visit from 9 to 5." {
		t.Fatalf("got %d calls and answer %q", calls, answer)
	}
}
