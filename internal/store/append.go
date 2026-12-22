package store

import (
	"fmt"
	"os"
)

// AppendLines appends whole lines to f, which the caller holds locked and opened
// for appending. It first trims a torn tail. When it returns an error, none of
// the lines are stored.
func (s *Store) AppendLines(f *os.File, lines []byte) error {
	if err := TrimTail(f); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	before := info.Size()
	write := (*os.File).Write
	if s.write != nil {
		write = s.write
	}
	if _, err := write(f, lines); err != nil {
		if terr := f.Truncate(before); terr != nil {
			return fmt.Errorf("%w (and the partial line could not be removed: %v)", err, terr)
		}
		return err
	}
	return nil
}
