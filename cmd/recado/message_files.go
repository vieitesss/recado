package main

import (
	"fmt"
	"os"

	"github.com/vieitesss/recado/internal/attachment"
	"github.com/vieitesss/recado/internal/envelope"
)

func messageAttachments(files []string) ([]envelope.Attachment, error) {
	if len(files) == 0 {
		return nil, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("cannot resolve current directory: %w", err)
	}
	filesRead, err := attachment.Read(files, cwd)
	if err != nil {
		return nil, err
	}
	out := make([]envelope.Attachment, 0, len(filesRead))
	for _, a := range filesRead {
		if err := validateSenderAttachment(a); err != nil {
			return nil, err
		}
		out = append(out, envelope.Attachment{Name: a.Name, Path: a.Path, Data: a.Data})
	}
	return out, nil
}

func validateSenderAttachment(a attachment.Attachment) error {
	for _, s := range []string{a.Passed, a.Path, a.Name} {
		for _, r := range s {
			if r < ' ' || r == 0x7f {
				return fmt.Errorf("attachment %s: path or name contains a control character", a.Passed)
			}
		}
	}
	return nil
}
