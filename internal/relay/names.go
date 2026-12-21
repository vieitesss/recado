package relay

import (
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/vieitesss/recado/internal/addr"
)

// upstreamNames are the names this installation goes by in a remote Outbox:
// its permanent id, and every hostname seen while the Relay runs, for agents
// started when the hostname was the return address.
type upstreamNames struct {
	id       string
	machine  string
	hostname func() (string, error)
	log      io.Writer
	now      func() time.Time
	hosts    []string
	warned   map[string]bool
}

// refresh adds the current hostname, when it can name an Upstream.
func (n *upstreamNames) refresh() {
	get := n.hostname
	if get == nil {
		get = os.Hostname
	}
	host, err := get()
	if err != nil || host == n.id || slices.Contains(n.hosts, host) {
		return
	}
	if _, err := addr.Parse("recado+upstream://" + host + "/agent"); err != nil {
		return
	}
	n.hosts = append(n.hosts, host)
}

// list puts the id last: a remote recado that reads one --host keeps the last.
func (n *upstreamNames) list() []string {
	return append(slices.Clone(n.hosts), n.id)
}

// skipped sees the records the remote Outbox skipped for other names. A name
// this installation goes by now, such as a hostname that changed after the
// stream started, stops the stream before the cursor passes it; the next pull
// asks for it. Any other name is logged once as a warning.
func (n *upstreamNames) skipped(others map[string]int) error {
	n.refresh()
	names := make([]string, 0, len(others))
	for name := range others {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == n.id || slices.Contains(n.hosts, name) {
			return fmt.Errorf("outbox on machine %q skipped messages for %q, a name this installation goes by; reconnecting", n.machine, name)
		}
	}
	for _, name := range names {
		if n.warned[name] {
			continue
		}
		if n.warned == nil {
			n.warned = map[string]bool{}
		}
		n.warned[name] = true
		count := others[name]
		noun := "messages"
		if count == 1 {
			noun = "message"
		}
		_, _ = fmt.Fprintf(n.log, "%s: warning: outbox on machine %q holds %d %s for upstream %q, not this installation (id %s); this relay does not deliver them\n",
			n.now().UTC().Format(time.RFC3339), n.machine, count, noun, name, n.id)
	}
	return nil
}
