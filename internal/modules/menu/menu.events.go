package menu

// Outbox/SSE event kinds the menu module emits (RFC §8c). stock.changed drives the guest menu's
// live sold-out marks and the kitchen board; menu.published refreshes a guest's cached menu.
const (
	// EventStockChanged — an availability (86-board) state changed; branch + guest streams refresh.
	EventStockChanged = "menu.stock.changed"
	// EventMenuPublished — a menu group went live / was edited; connected guests re-pull.
	EventMenuPublished = "menu.published"
)
