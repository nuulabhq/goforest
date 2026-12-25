# Reject stale edits with a version column

Let two editors work on the same notice and detect when one tries to overwrite a newer revision.

## Carry the revision through the edit form

An editor opens a notice at revision 3, leaves the page open and returns after another editor has saved revision 4. Reading the latest row at submission time gives you revision 4. Writing that row without comparing it to the form's original revision would silently accept the stale edit.

Include the version in both the read response and the write request. Compare the submitted version with the loaded row, then ask the repository to enforce the same check in SQL. That second check handles changes between your read and your update.

## Implement a revision-aware service

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/orm"
)

type Notice struct {
	orm.Model
	ParkID  int64  `orm:"index,notNull"`
	Body    string `orm:"notNull" validate:"required"`
	Version int64  `orm:"version,notNull"`
}

type EditNotice struct {
	Body     string `json:"body"`
	Expected int64  `json:"version"`
}

func Revise(ctx context.Context, engine *orm.Engine, parkID, id int64, edit EditNotice) (*Notice, error) {
	if edit.Expected < 1 {
		return nil, errors.New("expected version is required")
	}
	repo := orm.NewRepository[Notice](engine)
	current, err := repo.Query().WhereEq("park_id", parkID).WhereEq("id", id).First(ctx)
	if err != nil {
		return nil, err
	}
	if current.Version != edit.Expected {
		return nil, orm.ErrOptimisticLock
	}
	current.Body = strings.TrimSpace(edit.Body)
	if err := repo.Update(ctx, current); err != nil {
		return nil, err
	}
	return current, nil
}
```

Use a signed integer such as `int64` for the version field. On creation a zero version is initialized to one. Migrate existing rows to a non-null starting revision before using this form. The implementation reads and writes a signed integer through reflection, so a pointer or an unsigned version field is unsuitable.

[Repository.Update](/reference/orm#Repository.Update) writes the next revision and checks the primary key and current revision together. The following SQL shows the important part of the operation. The actual update also writes the other writable fields, including the update timestamp.

```sql
UPDATE notices
SET body = $1, version = $2
WHERE id = $3 AND version = $4
```

For a change from revision 3 to 4, the last bound argument is 3. If another writer has already committed revision 4, the statement matches zero rows. Forest returns `orm.ErrOptimisticLock`. If the update succeeds, the Go object also advances to version 4.

```mermaid
flowchart TD
    A[Submit revision 3] --> B{Row still at 3?}
    B -->|No| C[Return conflict]
    B -->|Yes| D[Update if version is 3]
    D --> E{One row changed?}
    E -->|No| C
    E -->|Yes| F[Return revision 4]
```

## Return an actionable conflict

In a Forest handler, use the authenticated park ID and the decoded form. A successful response supplies the revision for the next edit.

```go
saved, err := Revise(c.Context(), engine, parkID, id, form)
switch {
case errors.Is(err, orm.ErrOptimisticLock):
    return forest.Conflict("notice changed, reload before saving")
case errors.Is(err, orm.ErrNotFound):
    return forest.NotFound("notice unavailable")
case err != nil:
    return err
default:
    return c.OK(saved)
}
```

Preserve the editor's unsaved text, load the newest version and offer an explicit merge. Retrying with a fresh version while blindly reapplying the old body can erase the competing edit. A record deleted after the initial read also produces a zero-row update. Reload using the same access policy before telling the user which event occurred.

## Audit every writer

A version column protects writes that actually compare and advance it. Builder updates, increments, deletes and [upserts](/docs/orm-data/batch-upsert) take different paths. Standardize all editorial writes on the same service. If park ownership can change, that operation must participate in the same version policy as well.

Read the full model before an entity update. A projection can leave the version at zero or clear unselected fields. For a narrow patch, an alternative is to filter a builder by park, ID and expected version and explicitly assign `version: expected + 1` in the patch map. Check the affected count yourself. That path skips model hooks and automatic version handling.

## Reproduce a collision

Load the same row twice into independent pointers. Change both bodies. Save the first and expect the version to advance once. Saving the second should return the conflict error and leave the first body in storage. Run the repository's own regression test from the checkout.

```bash
go test ./orm -run TestORMQueryCacheAndOptimisticLocking -v
```

For a short operation that must make a decision using the current capacity of a shared resource, see [row locking](/docs/orm-data/row-locking).
