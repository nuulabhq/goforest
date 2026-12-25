package auth

import (
	"strings"

	"github.com/nuulabhq/goforest"
)

// TenantGuard requires a principal set by a preceding authentication guard.
// The path parameter must exactly match a nonblank string in Principal.Meta
// under metaKey. A missing or mismatched tenant returns 404. Scope resource
// lookups and writes to this tenant and check action permissions separately.
func TenantGuard(param, metaKey string) forest.Guard {
	return PolicyGuard(func(ctx *forest.Ctx, p *Principal) (bool, error) {
		tenant, _ := p.Meta[metaKey].(string)
		if strings.TrimSpace(metaKey) == "" || strings.TrimSpace(param) == "" ||
			strings.TrimSpace(tenant) == "" || ctx.Param(param) != tenant {
			return false, forest.NotFound("not found")
		}
		return true, nil
	})
}
