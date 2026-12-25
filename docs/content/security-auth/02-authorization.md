# Authorize a resource action

Check a caller’s scope, apply an ownership policy to a stored record and prevent an edit from racing with publication.

## Ask three separate questions

A documentation editor wants to revise an article. Authentication establishes the caller's identity. A scope guard checks whether this credential permits writes. An ownership rule then decides whether this caller may change the selected article.

[Principal](/reference/auth#Principal) carries a subject, roles, scopes and optional metadata. Choose a guard whose matching behavior reflects the rule you want.

| Guard | Condition for an authenticated principal |
| --- | --- |
| [RolesGuard](/reference/auth#RolesGuard) | At least one listed role matches |
| [ScopesGuard](/reference/auth#ScopesGuard) | Every required scope matches |
| [AnyScopeGuard](/reference/auth#AnyScopeGuard) | At least one required scope matches |
| [PolicyGuard](/reference/auth#PolicyGuard) | Each supplied policy permits access |

A principal scope of `*` satisfies `HasScope`. Named roles use exact equality. A role called `admin` has no inherent authority unless one of your policies grants it.

## Update a draft with a conditional write

Use `auth.JWTGuard` to resolve the caller and `ScopesGuard` to admit credentials intended for article updates. Then load the article and pass it to an ability. The repository's write contract checks that the same owner and version are still current and the article is still a draft.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type Article struct {
	ID, Owner string
	Version   int
	Published bool
}
type Edit struct {
	ID    string `path:"id" json:"-" validate:"required"`
	Title string `json:"title" validate:"required,min=2"`
}
type Store interface {
	Load(context.Context, string) (Article, error)
	UpdateDraft(context.Context, Article, string) (bool, error)
}

func MountArticles(r *forest.Router, tokens *auth.JWT, store Store) {
	policy := auth.NewAbility().
		Allow("editor", "update", "article", func(p *auth.Principal, target any) bool {
			row, ok := target.(Article)
			return ok && !row.Published && row.Owner == p.Subject
		}).
		Deny("suspended", "update", "article")
	r.PUT("/articles/:id", forest.HandleVoid(func(c *forest.Ctx, edit Edit) error {
		p, ok := auth.PrincipalFromCtx(c)
		if !ok || p == nil || p.Subject == "" {
			return forest.Unauthorized("sign in required")
		}
		row, err := store.Load(c.Context(), edit.ID)
		if err != nil {
			return err
		}
		if !policy.Can(p, "update", "article", row) {
			return forest.Forbidden("draft unavailable")
		}
		applied, err := store.UpdateDraft(c.Context(), row, edit.Title)
		if err != nil {
			return err
		}
		if !applied {
			return forest.Conflict("reload the article")
		}
		return nil
	})).Guards(auth.JWTGuard(tokens), auth.ScopesGuard("articles:write"))
}
```

A successful edit returns `204`. A matching resource permission alone cannot compensate for a missing scope. A competing publish between `Load` and `UpdateDraft` must fail the write. For example, a PostgreSQL implementation can run this statement and check the affected row count.

```sql
UPDATE articles
SET title = $1, version = version + 1
WHERE id = $2 AND owner_id = $3 AND version = $4 AND published = false
```

Supply the ID, owner and version from the stored row. Scope both queries to the tenant as well if article IDs are only unique within an organization. The example assumes globally unique IDs.

## Isolate tenant data

In Forest v0.6.0 or later, use [TenantGuard](/reference/auth#TenantGuard) after a guard that sets a verified principal. For `/teams/:team/articles/:id`, the following chain requires a nonblank string under `Principal.Meta["team_id"]` that matches the route. The last guard checks the action.

```go
r.DELETE("/teams/:team/articles/:id", deleteDraft).
	Guards(signIn, auth.TenantGuard("team", "team_id"), auth.RolesGuard("editor"))
```

For an existing `net/http` handler with a session store, [TenantSession](/reference/forest#TenantSession) combines the credential lookup with the tenant check. Give it a function that accepts the complete `Authorization` value, including the scheme. Read membership and roles from that session.

```go
// Requires Forest after v0.5.0.
package example

import (
	"context"
	"net/http"

	"github.com/nuulabhq/goforest"
)

type Session struct {
	Team   string
	Editor bool
}

type DeleteDraft func(ctx context.Context, team, id string) (bool, error)

func MountDelete(router *forest.Router, lookup func(string) (Session, bool), remove DeleteDraft) {
	router.DELETE("/teams/:team/articles/:id", func(w http.ResponseWriter, r *http.Request) {
		s, failure := forest.TenantSession(r, "team", lookup, func(s Session) string { return s.Team })
		if failure != nil {
			w.WriteHeader(failure.Status)
			return
		}
		if !s.Editor {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		removed, err := remove(r.Context(), s.Team, r.PathValue("id"))
		switch {
		case err != nil:
			w.WriteHeader(http.StatusInternalServerError)
		case !removed:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}
```

Have the repository execute a conditional delete such as `DELETE FROM articles WHERE team_id = $1 AND id = $2 AND published = false`. The session proves membership. Only the repository can enforce that the article belongs to that team at the moment of the write.

Test missing, repeated and invalid credentials (`401`), a different team in the URL (`404`), a reader (`403`) and an editor who successfully deletes a draft (`204`). Send conflicting `X-Tenant` and `X-Role` headers in the denial cases. Verify that the other team's draft remains intact. For runnable request tests, see [the two authorization examples](/docs/cli-deployment/api-lookup#exercise-the-http-examples-in-a-checkout).

## Place each check in the request flow

1. Attach [Passport authentication](/docs/security-auth/passport) or a verifier guard before reading `PrincipalFromCtx`. Return 401 if the route has no authenticated principal.
2. Apply `auth.ScopesGuard("articles:write")` on the route. A caller lacking the required permission receives 403 before the application performs the write.
3. Parse the article ID and load the current row using the caller's tenant context. Pass that row to [Ability.Can](/reference/auth#Ability.Can). Use the stored owner and publication state for the decision.
4. Apply the same ownership and draft constraints in the update or transaction. Handle a zero-row result, since the record may have changed since the earlier read.

[Ability.Guard](/reference/auth#Ability.Guard) calls `Can` with the principal, action and resource name. It supplies no target object. It works for the reviewer's unconditional read rule. The editor rule needs a concrete article, so evaluate it after loading the target or in a policy that loads it.

## Diagnose unexpected access decisions

Start with the principal actually available on the request. Inspect the subject, required permission and selected action in a controlled test. Avoid logging credentials. Check whether a broad rule matched. Forest treats `manage` and `*` as wildcard actions and `*` as a wildcard for the resource or role.

For a write endpoint, retain three HTTP-level tests in addition to the decision table. Send no credentials, a recognized identity with insufficient scopes and a fully authorized owner. Verify the repository's write count for each outcome.

Add a fourth case where another editor publishes the draft between lookup and update. Make the repository return a zero-row update for that case. Assert that the request reports a conflict and leaves the published version untouched. This separates a stale edit from a failed scope check.

```bash
go test ./auth -run 'Test(SessionsBasicOptionalScopesAndCASLAbility|JWTPasswordAndRBACGuards)$' -v
```

For session changes after login, see [refresh token rotation](/docs/security-auth/refresh-tokens).

## Prove the policy with a decision table

The following test models an editor who can update owned articles, a reviewer who can read any article, and a suspended user who cannot update anything. Save `article_policy_test.go` and run `go test -v /path/to/article_policy_test.go` from a Forest checkout.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest/auth"
)

type policyArticle struct {
	Owner     string
	Published bool
}

func TestArticlePermissions(t *testing.T) {
	canEditDraft := func(p *auth.Principal, target any) bool {
		article, ok := target.(policyArticle)
		return ok && article.Owner == p.Subject && !article.Published
	}
	ability := auth.NewAbility().
		Allow("editor", "update", "article", canEditDraft).
		Allow("reviewer", "read", "article").
		Deny("suspended", "update", "article")

	editor := &auth.Principal{Subject: "rae", Roles: []string{"editor"}}
	reviewer := &auth.Principal{Subject: "kit", Roles: []string{"reviewer"}}
	suspended := &auth.Principal{Subject: "rae", Roles: []string{"editor", "suspended"}}
	draft := policyArticle{Owner: "rae"}
	for _, tc := range []struct {
		name   string
		actor  *auth.Principal
		action string
		target any
		want   bool
	}{
		{"owner", editor, "update", draft, true},
		{"different owner", editor, "update", policyArticle{Owner: "kit"}, false},
		{"already published", editor, "update", policyArticle{Owner: "rae", Published: true}, false},
		{"missing record", editor, "update", nil, false},
		{"reviewer read", reviewer, "read", draft, true},
		{"reviewer update", reviewer, "update", draft, false},
		{"suspended owner", suspended, "update", draft, false},
		{"anonymous", nil, "read", draft, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ability.Can(tc.actor, tc.action, "article", tc.target)
			if got != tc.want {
				t.Fatalf("permission = %t, want %t", got, tc.want)
			}
		})
	}
}
```

The suspended editor matches both an allow rule and a deny rule. The deny wins. Remove it and the suspended-owner case fails. Change the target to a pointer and the type assertion in `canEditDraft` fails. Match the concrete type returned by your repository and include that case in the table.
