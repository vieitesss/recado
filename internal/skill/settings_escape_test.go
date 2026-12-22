package skill

import (
	"os"
	"strings"
	"testing"
)

// The users' files are indented as recado writes them, so that removing
// recado's hooks must give back the same bytes. They hold what Go's encoder
// would rewrite: &, <, >, a line separator, and escapes already in the file.
const escapedUsersSettings = `{
  "env": {
    "A&<B>": "x && y < z > w"
  },
  "<R&D>": "an earlier \u0026\u0026 stays, as do \/ and ` + "\u2028" + `",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "<a&b>",
        "hooks": [
          {
            "type": "command",
            "command": "test -f in && sort < in > out",
            "<&>": "` + "\u2028" + `"
          }
        ],
        "\u0041&": 1
      }
    ],
    "On<A&B>` + "\u2028" + `": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "echo \u003e && true"
          }
        ]
      }
    ]
  }
}
`

const escapedUsersAgyHooks = `{
  "lint<&>": {
    "PostToolUse": [
      {
        "type": "command",
        "command": "a && b < c > d"
      }
    ]
  },
  "<R&D>": "an earlier \u0026\u0026 stays, as do \/ and ` + "\u2028" + `",
  "recado": {
    "PreToolUse": [
      {
        "type": "command",
        "command": "test -f in && sort < in > out",
        "<&>": "` + "\u2028" + `"
      }
    ],
    "On<A&B>` + "\u2028" + `": [
      {
        "type": "command",
        "command": "echo \u003e && true",
        "\u0041&": 1
      }
    ],
    "note<&>": "not <a> list && left alone"
  }
}
`

func TestHooksKeepTheUsersCharacters(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hooks func(string) Hooks
		user  string
		// mixed is user with an older recado hook beside one of the user's, so
		// that removing it rewrites what holds them both.
		mixed string
	}{
		{"grouped", claudeSettings, escapedUsersSettings, strings.Replace(escapedUsersSettings,
			`"hooks": [
          {`, `"hooks": [
          {"type": "command", "command": "recado hook claude old"},
          {`, 1)},
		{"flat", agyHooks, escapedUsersAgyHooks, strings.Replace(escapedUsersAgyHooks,
			`"PreToolUse": [`, `"PreToolUse": [
      {"type": "command", "command": "recado hook agy old"},`, 1)},
	} {
		for start, data := range map[string]string{"the user's file": tc.user, "beside an older recado": tc.mixed} {
			t.Run(tc.name+", "+start, func(t *testing.T) {
				path := writeSettings(t, data)
				h := tc.hooks(path)

				if err := h.Install(); err != nil {
					t.Fatal(err)
				}
				installed := readFile(t, path)
				// Every line the user wrote is still there, give or take the
				// comma that now follows it.
				for _, line := range strings.Split(tc.user, "\n") {
					if !strings.Contains(installed, strings.TrimSuffix(strings.TrimSpace(line), ",")) {
						t.Errorf("install rewrote the line %q:\n%s", line, installed)
					}
				}
				if err := h.Install(); err != nil {
					t.Fatal(err)
				}
				if again := readFile(t, path); again != installed {
					t.Errorf("a second install changed the file from\n%s\nto\n%s", installed, again)
				}

				if removed, err := h.Remove(); err != nil || !removed {
					t.Fatalf("Remove = %v, %v", removed, err)
				}
				if got := readFile(t, path); got != tc.user {
					t.Errorf("after remove =\n%s\nwant\n%s", got, tc.user)
				}
			})
		}

		t.Run(tc.name+", removed from a file never reinstalled", func(t *testing.T) {
			path := writeSettings(t, tc.mixed)
			if _, err := tc.hooks(path).Remove(); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != tc.user {
				t.Errorf("after remove = %v\n%s\nwant\n%s", err, data, tc.user)
			}
		})
	}
}
