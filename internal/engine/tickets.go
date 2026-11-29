package engine

import (
	"context"

	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/orchestrator"
)

// CodeTicketsUnset is the code of the tickets part when no TicketReader was
// given, and CodeTicketsPrereq when a part it needs failed.
const (
	CodeTicketsUnset  = "tickets_unset"
	CodeTicketsPrereq = "tickets_prereq"
)

// TicketEnv is what a TicketReader gets: the snapshot as far as it is filled
// (Tickets is not), the loaded configuration, the label ids, the trusted
// list, and the report of the goal step of this cycle. A reader is called only
// when the host time, the configuration, the label ids and the trusted list
// were all read.
type TicketEnv struct {
	Snapshot orchestrator.Snapshot
	Config   *config.Config
	Labels   LabelIDs
	Trust    *Trust
	Goals    GoalReport
}

// TicketReader fills the Tickets part of the snapshot, with a verdict for each
// ticket. U5 builds it. It must give a failed Read for anything it could not
// read, and never a partial list as a good one.
type TicketReader interface {
	ReadTickets(ctx context.Context, env TicketEnv) orchestrator.Read[[]orchestrator.Ticket]
}

// UnsetTickets is the reader used when none is given: no tickets are read, so
// the engine starts nothing.
type UnsetTickets struct{}

// ReadTickets always fails.
func (UnsetTickets) ReadTickets(context.Context, TicketEnv) orchestrator.Read[[]orchestrator.Ticket] {
	return orchestrator.Failed[[]orchestrator.Ticket](CodeTicketsUnset)
}
