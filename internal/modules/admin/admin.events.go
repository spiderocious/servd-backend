package admin

// The admin module emits no outbox/SSE events of its own: its side effects are (1) audit-log
// writes, handled directly through the AuditLog seam, and (2) money/state mutations delegated to
// the payment/payout/business services, which emit their own events. This file exists to keep the
// module anatomy uniform (every module has <name>.events.go) and to record that intentional
// absence — if admin later needs to notify operators in realtime, its event kinds belong here.
