package tenant

import "errors"

// Reasons a tenant refuses an object.
const (
	ReasonNotAllowed    = "NotAllowed"
	ReasonQuotaExceeded = "QuotaExceeded"
	ReasonAccountLimit  = "AccountLimit"
)

// Refusal is the answer "no" from a tenant check. It is not a failure: the
// caller records Message on the object and, if Waits is true, tries again later.
type Refusal struct {
	Reason  string
	Tenant  string
	Message string
}

func (r *Refusal) Error() string { return r.Message }

// Waits reports whether the refusal can clear on its own. A quota or an account
// limit can; a name that is not on the allow list cannot.
func (r *Refusal) Waits() bool {
	return r.Reason == ReasonQuotaExceeded || r.Reason == ReasonAccountLimit
}

// AsRefusal returns the Refusal in err, if there is one.
func AsRefusal(err error) (*Refusal, bool) {
	var r *Refusal
	if errors.As(err, &r) {
		return r, true
	}
	return nil, false
}

// IsRefusal reports whether err is, or wraps, a Refusal.
func IsRefusal(err error) bool {
	_, ok := AsRefusal(err)
	return ok
}
