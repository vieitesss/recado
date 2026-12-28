package main

import (
	"errors"
	"strings"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

// hookModelReporter is implemented by adapters whose model arrives in the
// hook input instead of --model, such as Antigravity's modelName.
type hookModelReporter interface {
	HookModel() string
}

func hookModel(h harness.Harness, req harness.HookRequest) string {
	if model := strings.TrimSpace(req.Model); model != "" {
		return model
	}
	if reporter, ok := h.(hookModelReporter); ok {
		return strings.TrimSpace(reporter.HookModel())
	}
	return ""
}

// recordHookModel updates the session's recorded model from a hook that carries
// one. A hook without a model leaves the recorded model alone.
func recordHookModel(svc *deliver.Service, h harness.Harness, id, model string, process int) error {
	if model == "" {
		return nil
	}
	err := svc.Store.UpdateAgent(id, func(agent *store.Agent) bool {
		if agent.Harness != h.Name() {
			return false
		}
		if process > 0 && agent.PID != process {
			return false
		}
		if agent.Model == model {
			return false
		}
		agent.Model = model
		return true
	})
	var damaged *store.DamagedError
	if errors.Is(err, store.ErrUnknownAgent) || errors.As(err, &damaged) {
		return nil
	}
	return err
}
