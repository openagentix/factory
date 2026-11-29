package engine

import "github.com/openagentix/factory/internal/store"

func storeFilter(ticket int) store.RunFilter { return store.RunFilter{Ticket: ticket} }
