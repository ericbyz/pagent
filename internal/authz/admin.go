// Package authz is the independent permission layer (review §16 /
// architecture.md「权限层目标形态」): TOS identity resolution, CSRF,
// bridge scope and the scoped-confirmation grants live here; the server
// package keeps only thin HTTP transport (middleware, handlers).
//
// Identity (Phase C): there is no local account anymore. Every human
// request carries the platform session cookies, resolved into a Subject
// (TOS username + role) by TOSValidator.Identify. Bridge requests present
// their per-spawn token (internal/agent). Later phases attach the tool
// policy and the file fence to the same Decision interface and namespace
// grants/state per subject.
package authz

// Service aggregates the authz building blocks behind one handle. The
// server (transport) holds this; later phases attach policy and fence
// decision backends here too.
type Service struct {
	TOS *TOSValidator
}

// NewService builds the stack. The TOS origin resolver is wired by the
// caller (it reads the runtime configuration).
func NewService() *Service {
	return &Service{
		TOS: NewTOSValidator(),
	}
}
