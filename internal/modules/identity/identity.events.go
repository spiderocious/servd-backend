package identity

// Outbox event kinds the identity module emits (RFC §8c). Written to the transactional outbox in
// the same tx as the state change; the worker fans them out (SSE / email / audit). Kept as
// constants so producers and the worker's router agree on the wire string.
const (
	// EventBusinessCreated — a new business + owner was provisioned (signup). Drives the welcome
	// email and the admin "new signup" audit entry.
	EventBusinessCreated = "identity.business.created"
	// EventStaffCreated — a staff member was added to a business.
	EventStaffCreated = "identity.staff.created"
	// EventRoleUpdated — a custom role's permissions changed; branches may need to re-pull.
	EventRoleUpdated = "identity.role.updated"
	// EventDeviceLocked — a POS device was locked (too many PIN failures or manual lock).
	EventDeviceLocked = "identity.device.locked"
	// EventNewSignIn — an owner signed in. Drives the "new sign-in" security email (06). Best-effort,
	// emitted outside the login tx; the email dedupes per (business + device) so the same device does
	// not re-alert on every login.
	EventNewSignIn = "identity.new_sign_in"
)
