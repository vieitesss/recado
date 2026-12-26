package wait

import "testing"

func TestHarnessError(t *testing.T) {
	line := "Quota limit reached  (Google AI Pro)"
	dialog := "Working...\n" + line + "\n> Upgrade to AI Ultra\n"

	t.Run("quota dialog at line start", func(t *testing.T) {
		got, immediate := HarnessError(dialog)
		if got != line || !immediate {
			t.Fatalf("HarnessError = %q, %v, want %q, true", got, immediate, line)
		}
	})

	t.Run("quota dialog wins over an older error line", func(t *testing.T) {
		screen := "API error: rate limit exceeded\n" + dialog
		got, immediate := HarnessError(screen)
		if got != line || !immediate {
			t.Fatalf("HarnessError = %q, %v, want %q, true", got, immediate, line)
		}
	})

	t.Run("ordinary error line is not immediate", func(t *testing.T) {
		got, immediate := HarnessError("Working...\nAPI error: rate limit exceeded\n")
		if got != "API error: rate limit exceeded" || immediate {
			t.Fatalf("HarnessError = %q, %v, want the error line, false", got, immediate)
		}
	})

	t.Run("quota dialog mid-line is not a match", func(t *testing.T) {
		got, immediate := HarnessError("Working... Quota limit reached  (Google AI Pro)")
		if got != "" || immediate {
			t.Fatalf("HarnessError mid-line = %q, %v, want empty, false", got, immediate)
		}
	})

	t.Run("lone quota title is not a dialog", func(t *testing.T) {
		got, immediate := HarnessError(line + "\n")
		if got != "" || immediate {
			t.Fatalf("HarnessError lone title = %q, %v, want empty, false", got, immediate)
		}
	})
}
