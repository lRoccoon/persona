package host

import "context"

// Caller is the authenticated principal of one relayed request.
type Caller struct {
	device, role, extension string
	full                    bool
}

// NewCaller is the caller the host authenticated. full: the role is a signed-in device's own, not a narrowed one.
func NewCaller(device, role, extension string, full bool) Caller {
	return Caller{device: device, role: role, extension: extension, full: full}
}

// OwnerDevice is the user's own signed-in device, false for an extension or a narrowed caller.
func (c Caller) OwnerDevice() (string, bool) {
	return c.device, c.full && c.extension == "" && c.device != ""
}

// Identity is the role and, for an extension's call, the extension to relay the request as.
func (c Caller) Identity() (role, extension string) { return c.role, c.extension }

type proxyCredentialKey struct{}

// WithProxyCredential attaches the run bearer token the generic reverse proxy
// must send to the extension process. The module's HTTP entry sets it after
// admission; the manager proxy reads it without knowing the module id.
func WithProxyCredential(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, proxyCredentialKey{}, token)
}

// ProxyCredential returns the admitted run bearer token, if any.
func ProxyCredential(ctx context.Context) (string, bool) {
	token, ok := ctx.Value(proxyCredentialKey{}).(string)
	return token, ok && token != ""
}
