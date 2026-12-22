package skill

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Hooks is the hook configuration recado installs in a harness's JSON settings
// file, beside whatever the user wrote there. Every command recado installs
// starts with Prefix, which is how Install, Inspect and Remove recognise
// recado's own entries: no other key, hook or value of the file is touched, and
// the keys keep their order.
type Hooks struct {
	Path    string      // the harness's settings file
	Prefix  string      // every command recado owns starts with it
	Entries []HookEntry // what recado installs, in order
	// Later, if set, returns what recado installs after Entries and is costly
	// to decide. Remove goes by Prefix and never calls it.
	Later   func() []HookEntry
	Section string // top-level object holding the events; defaults to "hooks"
	Flat    bool   // events hold flat handler lists instead of matcher/hooks groups
}

// HookEntry is one hook recado installs: the event it fires on and its command.
type HookEntry struct {
	Event   string
	Command string
}

func (h Hooks) section() string {
	if h.Section != "" {
		return h.Section
	}
	return "hooks"
}

// Wanted is every entry recado installs, in order.
func (h Hooks) Wanted() []HookEntry {
	if h.Later == nil {
		return h.Entries
	}
	return slices.Concat(h.Entries, h.Later())
}

// Inspect reports whether Path holds recado's hook entries, and whether they
// are the ones this binary installs. Foreign never applies: the file belongs to
// the user, recado only adds entries to it.
func (h Hooks) Inspect() (State, error) {
	root, err := h.read()
	if err != nil {
		return 0, err
	}
	events, err := h.hooksOf(root)
	if err != nil {
		return 0, err
	}
	_, ours, err := h.stripOurs(events)
	if err != nil {
		return 0, err
	}
	if len(ours) == 0 {
		return Missing, nil
	}
	slices.SortFunc(ours, compareEntries)
	want := slices.Clone(h.Wanted())
	slices.SortFunc(want, compareEntries)
	if slices.Equal(ours, want) {
		return Current, nil
	}
	return Outdated, nil
}

// Install adds recado's hook entries, replacing any entries an older recado
// installed. It refuses a settings file that is not valid JSON.
func (h Hooks) Install() error {
	root, events, err := h.editable()
	if err != nil {
		return err
	}
	if events, _, err = h.stripOurs(events); err != nil {
		return err
	}
	for _, entry := range h.Wanted() {
		if events, err = h.addEntry(events, entry); err != nil {
			return err
		}
	}
	return h.write(setKey(root, h.section(), events))
}

// Remove deletes recado's hook entries and nothing else. It reports whether it
// removed anything.
func (h Hooks) Remove() (bool, error) {
	root, events, err := h.editable()
	if err != nil {
		return false, err
	}
	ours, removed, err := h.stripOurs(events)
	if err != nil {
		return false, err
	}
	if len(removed) == 0 {
		return false, nil
	}
	return true, h.write(setKey(root, h.section(), ours))
}

func (h Hooks) read() (object, error) {
	data, err := os.ReadFile(h.Path)
	if errors.Is(err, os.ErrNotExist) {
		return newObject(), nil
	}
	if err != nil {
		return object{}, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return newObject(), nil
	}
	root, err := decodeObject(data)
	if err != nil {
		return object{}, fmt.Errorf("%s: %w", h.Path, err)
	}
	return root, nil
}

func (h Hooks) editable() (object, object, error) {
	root, err := h.read()
	if err != nil {
		return object{}, object{}, err
	}
	events, err := h.hooksOf(root)
	return root, events, err
}

func (h Hooks) hooksOf(root object) (object, error) {
	section := h.section()
	raw, ok := root.get(section)
	if !ok {
		return newObject(), nil
	}
	events, err := decodeObject(raw)
	if err != nil {
		return object{}, fmt.Errorf("%s: %s: %w", h.Path, section, err)
	}
	return events, nil
}

func (h Hooks) write(root object) error {
	// A symlink is the user's, so it stays, and the file behind it is emptied.
	if root.len() == 0 && !isSymlink(h.Path) {
		if err := os.Remove(h.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	compact, err := root.MarshalJSON()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", "  "); err != nil {
		return err
	}
	out.WriteByte('\n')
	// The error would otherwise name only the temporary file.
	if err := writeFile(h.Path, out.Bytes()); err != nil {
		return fmt.Errorf("%s: %w", h.Path, err)
	}
	return nil
}

func (h Hooks) stripOurs(events object) (object, []HookEntry, error) {
	strip := stripOurs
	if h.Flat {
		strip = stripOursFlat
	}
	kept, removed, err := strip(events, h.Prefix)
	if err != nil {
		return object{}, nil, fmt.Errorf("%s: %w", h.Path, err)
	}
	return kept, removed, nil
}

func (h Hooks) addEntry(events object, entry HookEntry) (object, error) {
	add := addEntry
	if h.Flat {
		add = addEntryFlat
	}
	events, err := add(events, entry)
	if err != nil {
		return object{}, fmt.Errorf("%s: %w", h.Path, err)
	}
	return events, nil
}

func stripOursFlat(events object, prefix string) (object, []HookEntry, error) {
	kept := events.emptied()
	var removed []HookEntry
	for _, event := range events.keys {
		raw := bytes.TrimSpace(events.raw[event])
		if len(raw) == 0 || raw[0] != '[' {
			kept = kept.set(event, events.raw[event])
			continue
		}
		list, err := hookList(raw)
		if err != nil {
			return object{}, nil, fmt.Errorf("%s: %w", event, err)
		}
		var theirs []json.RawMessage
		for _, hook := range list {
			if command := hookCommand(hook); strings.HasPrefix(command, prefix) {
				removed = append(removed, HookEntry{Event: event, Command: command})
			} else {
				theirs = append(theirs, hook)
			}
		}
		if len(theirs) > 0 {
			kept = kept.set(event, marshal(hookListOf(theirs)))
		}
	}
	return kept, removed, nil
}

func addEntryFlat(events object, entry HookEntry) (object, error) {
	var list []json.RawMessage
	if raw, ok := events.get(entry.Event); ok {
		var err error
		if list, err = hookList(raw); err != nil {
			return object{}, fmt.Errorf("%s: %w", entry.Event, err)
		}
	}
	handler := marshal(newObject().
		set("type", marshal("command")).
		set("command", marshal(entry.Command)))
	return events.set(entry.Event, marshal(hookListOf(append(list, handler)))), nil
}

func stripOurs(events object, prefix string) (object, []HookEntry, error) {
	kept := events.emptied()
	var removed []HookEntry
	for _, event := range events.keys {
		list, err := hookList(events.raw[event])
		if err != nil {
			return object{}, nil, fmt.Errorf("%s: %w", event, err)
		}
		groups := make([]json.RawMessage, 0, len(list))
		for _, raw := range list {
			group, hooks, err := hookGroup(raw)
			if err != nil {
				return object{}, nil, fmt.Errorf("%s: %w", event, err)
			}
			var theirs []json.RawMessage
			var mine []string
			for _, hook := range hooks {
				if command := hookCommand(hook); strings.HasPrefix(command, prefix) {
					mine = append(mine, command)
				} else {
					theirs = append(theirs, hook)
				}
			}
			for _, command := range mine {
				removed = append(removed, HookEntry{Event: event, Command: command})
			}
			switch {
			case len(mine) == 0:
				groups = append(groups, raw)
			case len(theirs) > 0:
				raw, err := group.set("hooks", marshal(hookListOf(theirs))).MarshalJSON()
				if err != nil {
					return object{}, nil, err
				}
				groups = append(groups, raw)
			}
		}
		if len(groups) > 0 {
			kept = kept.set(event, marshal(hookListOf(groups)))
		}
	}
	return kept, removed, nil
}

func addEntry(events object, entry HookEntry) (object, error) {
	var list []json.RawMessage
	if raw, ok := events.get(entry.Event); ok {
		var err error
		if list, err = hookList(raw); err != nil {
			return object{}, fmt.Errorf("%s: %w", entry.Event, err)
		}
	}
	group := newObject().set("hooks", marshal(hookListOf([]json.RawMessage{
		marshal(newObject().
			set("type", marshal("command")).
			set("command", marshal(entry.Command))),
	})))
	raw, err := group.MarshalJSON()
	if err != nil {
		return object{}, err
	}
	return events.set(entry.Event, marshal(hookListOf(append(list, raw)))), nil
}

func hookList(raw json.RawMessage) ([]json.RawMessage, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("want a list of hooks: %w", err)
	}
	return list, nil
}

func hookGroup(raw json.RawMessage) (object, []json.RawMessage, error) {
	group, err := decodeObject(raw)
	if err != nil {
		return object{}, nil, fmt.Errorf("hook group: %w", err)
	}
	hooks, ok := group.get("hooks")
	if !ok {
		return group, nil, nil
	}
	list, err := hookList(hooks)
	if err != nil {
		return object{}, nil, err
	}
	return group, list, nil
}

func hookCommand(raw json.RawMessage) string {
	var hook struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(raw, &hook); err != nil {
		return ""
	}
	return hook.Command
}

func hookListOf(list []json.RawMessage) json.RawMessage {
	if list == nil {
		list = []json.RawMessage{}
	}
	return marshal(list)
}

func compareEntries(a, b HookEntry) int {
	if c := cmp.Compare(a.Event, b.Event); c != 0 {
		return c
	}
	return cmp.Compare(a.Command, b.Command)
}

// marshal is json.Marshal without the escaping of &, < and >, which would
// rewrite the user's text.
func marshal(v any) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

type object struct {
	keys []string
	raw  map[string]json.RawMessage
	// names holds each decoded key as the file spells it, quotes and escapes
	// included.
	names map[string]json.RawMessage
}

func newObject() object {
	return object{raw: map[string]json.RawMessage{}, names: map[string]json.RawMessage{}}
}

// emptied is o with no members, still spelling keys as o does.
func (o object) emptied() object {
	return object{raw: map[string]json.RawMessage{}, names: o.names}
}

func (o object) get(key string) (json.RawMessage, bool) {
	v, ok := o.raw[key]
	return v, ok
}

func (o object) set(key string, value json.RawMessage) object {
	if o.raw == nil {
		o.raw = map[string]json.RawMessage{}
	}
	if _, ok := o.raw[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.raw[key] = value
	return o
}

func setKey(o object, key string, v object) object {
	if v.len() == 0 {
		return o.del(key)
	}
	raw, err := v.MarshalJSON()
	if err != nil {
		panic(err)
	}
	return o.set(key, raw)
}

func (o object) del(key string) object {
	if _, ok := o.raw[key]; !ok {
		return o
	}
	delete(o.raw, key)
	o.keys = slices.DeleteFunc(o.keys, func(k string) bool { return k == key })
	return o
}

func (o object) len() int { return len(o.keys) }

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		name, ok := o.names[key]
		if !ok {
			name = marshal(key)
		}
		b.Write(name)
		b.WriteByte(':')
		b.Write(o.raw[key])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func decodeObject(data []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return object{}, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return object{}, errors.New("want a JSON object")
	}
	out := newObject()
	for dec.More() {
		start := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return object{}, err
		}
		key, ok := tok.(string)
		if !ok {
			return object{}, errors.New("want a key")
		}
		// Before the key's quote there is only space and the last comma.
		name := data[start:dec.InputOffset()]
		name = name[bytes.IndexByte(name, '"'):]
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return object{}, err
		}
		out = out.set(key, value)
		out.names[key] = name
	}
	if _, err := dec.Token(); err != nil {
		return object{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return object{}, errors.New("trailing data after the settings object")
	}
	return out, nil
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// linkTarget follows path's symlinks to the file they finally name, which need
// not exist. No path here is cleaned: the kernel has to resolve a ".." that
// follows a linked directory.
func linkTarget(path string) string {
	for range 40 { // the kernel's own limit on a chain
		target, err := os.Readlink(path)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			dir, _ := filepath.Split(path)
			target = dir + target
		}
		path = target
	}
	return path
}

func writeFile(path string, data []byte) error {
	path = linkTarget(path)
	dir, base := filepath.Split(path)
	// A bare name is in the working directory; CreateTemp takes "" for /tmp.
	dir = cmp.Or(dir, "."+string(filepath.Separator))
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+base+".*")
	if err != nil {
		return err
	}
	defer func() {
		if tmp != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	tmp = nil
	return nil
}
