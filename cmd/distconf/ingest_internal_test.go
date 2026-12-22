package main

import "testing"

// A writer is given as a client id or as the application subject the
// service binds it as; any other subject can never write as a source and
// is refused before the call.
func TestWriterSubject(t *testing.T) {
	accepted := map[string]string{
		"suomi-producer":                       "core://application/suomi-producer",
		"core://application/suomi-producer":    "core://application/suomi-producer",
		"0b6ec1e2-5a0e-4c5e-9f7c-2f1e8f8d1a3b": "core://application/0b6ec1e2-5a0e-4c5e-9f7c-2f1e8f8d1a3b",
	}

	for arg, want := range accepted {
		got, err := writerSubject(arg)
		if err != nil {
			t.Errorf("%q: unexpected error: %v", arg, err)

			continue
		}

		if got != want {
			t.Errorf("%q: got the subject %q, want %q", arg, got, want)
		}
	}

	refused := []string{
		"",
		"core://user/1234",
		"core://application/",
		"https://example.com/application/x",
	}

	for _, arg := range refused {
		got, err := writerSubject(arg)
		if err == nil {
			t.Errorf("%q: accepted as %q, want it refused", arg, got)
		}
	}
}
