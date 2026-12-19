package business

// Outbox event kinds the business module emits (RFC §8c). Written in the same tx as the change;
// the worker fans them out (SSE / audit). Constants so producers and the worker's router agree.
const (
	// EventBranchCreated — a new branch was added; admin dashboards + reports refresh their scope.
	EventBranchCreated = "business.branch.created"
	// EventSettingsUpdated — business settings changed; connected clients may re-pull preferences.
	EventSettingsUpdated = "business.settings.updated"
	// EventDeviceLocked — a POS/KDS device was locked or unlocked.
	EventDeviceLocked = "business.device.locked"
	// EventBusinessDeleted — the owner soft-deleted the business (gap c). The worker fans this out to
	// the audit log + any downstream cleanup when the outbox seam is wired here.
	EventBusinessDeleted = "business.deleted"
)
