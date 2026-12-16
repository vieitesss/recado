package deliver

import (
	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
)

func (s *Service) deliverRemote(env envelope.Envelope, from, to addr.Address) (Result, error) {
	delivered, err := remote.Client{Machines: s.Machines}.Deliver(env, from, to)
	if err != nil {
		return Result{}, err
	}
	state := store.StateStored
	if delivered.Pushed {
		state = store.StateQueued
	}
	return Result{Message: store.Message{Envelope: env, Short: delivered.Short, State: state}, Pushed: delivered.Pushed, Gone: delivered.Gone}, nil
}
