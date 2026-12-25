# File storage and signed links

Publish a park report to disk, verify a temporary download link and keep drafts separate from published files.

## Give every object a stable key

A ranger writes a trail report in a temporary workspace. Once it is approved, the public copy needs a stable path and a link that expires. Use one [Disk](/reference/storage#Disk) for drafts and another for published reports. Keep the disk name and object key with the report record so you can reconstruct the location after a restart.

Use application-generated keys such as `reports/cedar/revision-7.txt`. A new revision can be uploaded and checked before its key becomes active. Replacing a file in place lets an old link point at new content and makes a failed upload harder to recover from.

## Promote a draft and issue a download link

Pass separate [Disk](/reference/storage#Disk) instances for unpublished and public files. Derive the object name from a trusted revision number. Call this function only after checking that the caller can publish the report.

```go
package example

import (
	"context"
	"fmt"
	"time"

	"github.com/nuulabhq/goforest/storage"
)

func Publish(ctx context.Context, draft, public storage.Disk, revision uint64) (string, error) {
	key := fmt.Sprintf("cedar/revision-%d.txt", revision)
	src, err := draft.Get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("read draft %s: %w", key, err)
	}
	defer src.Close()
	if err := public.Put(ctx, key, src, "text/plain"); err != nil {
		return "", fmt.Errorf("copy report %s: %w", key, err)
	}
	return public.SignedURL(ctx, key, 10*time.Minute)
}
```

For a local trial, use a memory disk as the draft area and configure a local directory with the public URL prefix and a signing secret. This creates a URL. You still need a handler to serve the file and check its signature.

```go
draft := storage.NewMemoryDisk()
public, err := storage.NewLocalDisk("./published", "/reports", signingSecret)
if err != nil {
	return err
}
if err := draft.PutBytes(ctx, "cedar/revision-7.txt", []byte("Cedar open")); err != nil {
	return err
}
link, err := Publish(ctx, draft, public, 7)
```

If signing fails after `Put`, the public copy already exists. Retry signing for that revision. An earlier link may remain valid for the same key, so allocate a fresh revision when the contents change.

## Exercise the complete file lifecycle

Save this as `reports_test.go` and run `go test -run '^TestPublishReport$' -v`. The test uses a temporary directory and verifies the generated URL as a string. There is no external upload or HTTP server.

```go
package example_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/storage"
)

func TestPublishReport(t *testing.T) {
	ctx := context.Background()
	const secret = "test-only-report-signing"
	published, err := storage.NewLocalDisk(t.TempDir(), "/reports", secret)
	if err != nil {
		t.Fatal(err)
	}
	disks := storage.NewManager(storage.NewMemoryDisk()).Register("public", published)
	draft := disks.Disk()
	public := disks.Disk("public")
	const key = "cedar/revision-7.txt"
	if err := draft.Put(ctx, key, strings.NewReader("Cedar open"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	src, err := draft.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := public.Put(ctx, key, src, "text/plain"); err != nil {
		t.Fatal(err)
	}
	files, err := public.List(ctx, "cedar/")
	if err != nil || len(files) != 1 || files[0].Path != key {
		t.Fatalf("files=%v err=%v", files, err)
	}
	data, err := public.GetBytes(ctx, key)
	if err != nil || string(data) != "Cedar open" {
		t.Fatalf("report=%q err=%v", data, err)
	}
	link, err := public.SignedURL(ctx, key, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := forest.VerifySignedURL(link, secret); err != nil {
		t.Fatal(err)
	}
	if err := public.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := public.GetBytes(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected missing report, got %v", err)
	}
}
```

The key is identical on both disks, but deleting the published report leaves the draft intact. `Get` returns a reader that the caller closes. `GetBytes` is convenient for bounded text files. The test checks the file’s contents independently of the link because generating a link does not establish that a file exists.

## Pick a driver and understand buffering

| Driver | Suitable workload | Driver-specific behavior |
| --- | --- | --- |
| [NewMemoryDisk](/reference/storage#NewMemoryDisk) | Tests and temporary drafts | Holds the object in process memory. A restart clears it. |
| [NewLocalDisk](/reference/storage#NewLocalDisk) | Files on a mounted directory | `Put` copies to a newly created or truncated file. `Stat` returns filesystem metadata without persisting the supplied content type. |
| [NewS3Disk](/reference/storage#NewS3Disk) | S3-compatible object storage | `Put` reads the whole input before uploading. Size the upload limit and concurrency accordingly. |

For S3, [S3Config](/reference/storage#S3Config) accepts an endpoint, region, bucket, credentials, optional session token and HTTP client. The default region is `us-east-1` and the default client timeout is 30 seconds. Use `ForcePathStyle` for endpoints that expect the bucket in the path. The built-in list operation makes one listing request. Check the provider’s page limits before relying on it for a complete inventory.

## Serve a link deliberately

For memory and local disks, supply a base URL and signing secret. An empty base uses `/storage`. The application must serve the corresponding path and check [VerifySignedURL](/reference/forest#VerifySignedURL) before returning a protected file. Maintain a consistent URL shape across generation and verification. Avoid logging the full signed URL. Link lifetime and object lifetime are separate, so handle `ErrNotFound` even for a valid link.

S3 uses the provider’s signed GET URL. For direct uploads, the concrete S3 disk also has [PresignedPutURL](/reference/storage#S3Disk.PresignedPutURL). Pick the object key on the server and validate the completed upload before publishing it.

## Diagnose a missing file

[NewManager](/reference/storage#NewManager) registers its first disk as `default`. A nil argument creates an in-memory disk. Check named lookups at startup because an unregistered name returns nil. Import [storage.Module](/reference/storage#Module) to provide the manager and default disk to constructors. Verify that a worker on another host can access the chosen disk before handing it a key.

See the [document vault](/examples/12_doc_vault) and run the local tests, including the S3 fixture backed by a loopback HTTP server.

```bash
go test -count=1 -v ./storage -run '^Test(MemoryAndLocalDiskAndSignedURLs|S3DiskSigV4AndPresignedURLs)$'
```
