package wait

import "testing"

func TestHarnessErrorLineMatchesQuotaDialogTitleAtLineStart(t *testing.T) {
	line := "Quota limit reached  (Google AI Pro)"
	screen := "Working...\n" + line + "\n> Upgrade to AI Ultra\n"
	if got := HarnessErrorLine(screen); got != line {
		t.Fatalf("HarnessErrorLine = %q, want %q", got, line)
	}
	if got := QuotaDialogLine(screen); got != line {
		t.Fatalf("QuotaDialogLine = %q, want %q", got, line)
	}
	if !IsQuotaDialogLine(line) {
		t.Fatalf("IsQuotaDialogLine(%q) = false", line)
	}
	if got := HarnessErrorLine("Working... Quota limit reached  (Google AI Pro)"); got != "" {
		t.Fatalf("HarnessErrorLine mid-line = %q, want empty", got)
	}
	if got := QuotaDialogLine("Working... Quota limit reached  (Google AI Pro)"); got != "" {
		t.Fatalf("QuotaDialogLine mid-line = %q, want empty", got)
	}
	if got := HarnessErrorLine(line + "\n"); got != "" {
		t.Fatalf("HarnessErrorLine lone title = %q, want empty", got)
	}
	if got := QuotaDialogLine(line + "\n"); got != "" {
		t.Fatalf("QuotaDialogLine lone title = %q, want empty", got)
	}
}

func TestHarnessErrorLinePrefersQuotaDialogOverEarlierErrorLine(t *testing.T) {
	line := "Quota limit reached  (Google AI Pro)"
	screen := "API error: rate limit exceeded\nWorking...\n" + line + "\n> Upgrade to AI Ultra\n"
	if got := HarnessErrorLine(screen); got != line {
		t.Fatalf("HarnessErrorLine = %q, want %q", got, line)
	}
}
