# Connect any frontend

Run one Forest API and display its greeting in a browser, a server-rendered page or a native app. Every example reads the same JSON, so you can switch clients without changing the Go handler.

For a generated API, [install the universal TypeScript SDK](/docs/sdks/universal-sdk) to share typed queries between client and server. See [authentication](/docs/sdks/identity-providers) for the sign-in forms and [native clients](/docs/sdks/native-sdks) for Swift, Kotlin and Flutter. The examples below use Fetch or a platform HTTP client and work with a hand-written handler too.

## Start the API

Use the [v0.8.0 CLI](/docs/cli-deployment#start-with-the-project-wizard) in a directory where you can create a project. Leave this terminal running.

```bash
forest new trail-api
cd trail-api
go mod tidy
go run .
```

In a second terminal, verify the exact endpoint your frontend will call.

```bash
curl -i http://localhost:8080/api/greetings/Cedar
```

Expect HTTP 200 and this response body.

```json
{"message":"Timber, Cedar! Welcome to Forest."}
```

The route comes from `modules/greeting/greeting.go`. The app adds `/api`, the controller adds `/greetings` and the route captures `:name`. The name must have at least two characters. Try `/api/greetings/C` to exercise validation.

| Where your UI runs | Which URL to use |
| --- | --- |
| Inside the same Go application | Use `/api/greetings/Cedar`. [Generate HTML, React, Vue or Noxid](/docs/cli-deployment/starter-options#select-the-frontend) with `forest new trail-site --frontend react` or the equivalent flag. |
| Separate browser app | Use the HTTP origin of your local API during development. In production, use an HTTPS origin or proxy `/api` through the frontend host. [Configure CORS](#configure-browser-access) when the origins differ. |
| Frontend server or build process | Use an absolute URL reachable from that process. Inside separate containers, use service DNS. Keep credentials on the server. |
| Mobile or desktop app | Use an API address the device can reach. See [React Native, Flutter, SwiftUI, Kotlin and desktop clients](/docs/http-controllers/mobile-desktop). |

Choose a logo in the [frontend directory](/docs#frontends) or see the [additional web examples](/docs/http-controllers/web-clients) for Astro, Solid, Preact, Qwik, React Router, Remix, Gatsby, Ember, Lit, Alpine, htmx and jQuery.

## HTML and JavaScript

Save this as `index.html` in an empty folder outside the API project. Serve the folder with `python3 -m http.server 5173 --bind 127.0.0.1` and open [the form](http://127.0.0.1:5173). This example uses the browser's [Fetch API](https://developer.mozilla.org/en-US/docs/Web/API/Fetch_API/Using_Fetch). HTTP 400 and 500 responses resolve the promise, so check `response.ok` before using the data.

```html
<!doctype html>
<html lang="en">
  <meta charset="utf-8">
  <title>Forest greeting</title>
  <form id="greet">
    <label>Name <input name="visitor" value="Cedar" required minlength="2"></label>
    <button>Say hello</button>
  </form>
  <p id="result" role="status"></p>
  <script type="module">
    const form = document.querySelector('#greet')
    const result = document.querySelector('#result')
    form.addEventListener('submit', async event => {
      event.preventDefault()
      const name = new FormData(form).get('visitor').trim()
      if (name.length < 2) {
        result.textContent = 'Enter at least two characters.'
        return
      }
      form.querySelector('button').disabled = true
      result.textContent = 'Loading…'
      try {
        const response = await fetch('http://localhost:8080/api/greetings/' + encodeURIComponent(name))
        if (!response.ok) throw new Error('HTTP ' + response.status)
        const data = await response.json()
        result.textContent = data.message
      } catch (error) {
        result.textContent = 'Could not load the greeting. ' + error.message
      } finally {
        form.querySelector('button').disabled = false
      }
    })
  </script>
</html>
```

Enter **Cedar Bay** to see the encoded path in the browser's network panel. Stop the API and submit again to verify the error state. Restart the API before trying the next example.

## TypeScript

For the React, Vue and Next.js examples, save this shared request function in `forest.ts` beside the component. Keep the origin configurable in a deployed project. Validate the response at runtime, since a type annotation alone cannot verify JSON received from another process.

```ts
export async function greeting(name: string, signal?: AbortSignal): Promise<string> {
  const url = 'http://localhost:8080/api/greetings/' + encodeURIComponent(name)
  const response = await fetch(url, { signal, cache: 'no-store' })
  if (!response.ok) throw new Error('HTTP ' + response.status)
  const data: unknown = await response.json()
  if (!data || typeof data !== 'object' ||
      !('message' in data) || typeof data.message !== 'string') {
    throw new Error('Expected a greeting')
  }
  return data.message
}
```

For a larger API, explore `http://localhost:8080/docs` and use the document at `/openapi.json` to [share the API contract](/docs/http-controllers/openapi).

## React

In an existing React app, put the [request function](#typescript) in `src/forest.ts` and this component in `src/App.tsx`. The request runs when the visitor clicks the button. Disabling the button while waiting prevents duplicate submissions.

```tsx
import { useState } from 'react'
import { greeting } from './forest'

export default function App() {
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)
  async function load() {
    setBusy(true)
    try {
      setMessage(await greeting('Cedar'))
    } catch {
      setMessage('Could not reach Forest.')
    } finally {
      setBusy(false)
    }
  }
  return <>
    <button onClick={load} disabled={busy}>Say hello</button>
    <p role="status">{busy ? 'Loading…' : message}</p>
  </>
}
```

To bundle React into the Go binary, start with `forest new trail-ui --frontend react` and edit `web/src/react.jsx`. The [generated form](/docs/cli-deployment/starter-options#select-the-frontend) already uses a relative API URL.

## Vue

Place the [request function](#typescript) in `src/forest.ts` and this single-file component in `src/App.vue`. Vue's [lifecycle hooks](https://vuejs.org/guide/essentials/lifecycle.html) start the request after mounting and cancel it if the visitor navigates away.

```vue
<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { greeting } from './forest'

const message = ref('Loading…')
const request = new AbortController()
onMounted(async () => {
  try {
    message.value = await greeting('Cedar', request.signal)
  } catch {
    if (!request.signal.aborted) message.value = 'Could not reach Forest.'
  }
})
onUnmounted(() => request.abort())
</script>

<template>
  <p role="status">{{ message }}</p>
</template>
```

For the embedded Vue version, run `forest new trail-ui --frontend vue` and edit `web/src/vue.js`. Run `pnpm install` and `pnpm build` in `web/` before compiling the Go application.

## Noxid

Use the [v0.8.0 CLI and a Noxid compiler](/docs/cli-deployment/starter-options#build-a-noxid-app). The starter creates its own API, so stop the earlier server or choose another port. Run these commands from the parent directory for the new project.

```bash
forest new camp --frontend noxid --verify
cd camp
go run .
```

Open [the app](http://localhost:8080/), enter **Cedar** and choose **Say hello**. Expect `Timber, Cedar! Welcome to Forest.` without a page reload. The entire form lives in `web/src/App.nox`. Typing updates `draft`. The `greet` action copies it into `submitted` on form submission, so the SDK makes one request for the submitted name.

To isolate the request, try this smaller `App.nox` in the generated project. It reads a greeting for Cedar as soon as the component mounts.

```noxid
type Greeting { message: String }

resource GreetingByName(name: String): Greeting {
    get { FOREST "Greeting.get" }
    cache 30s
}

component App {
    resources { greeting = GreetingByName(name: "Cedar") }
    view {
        <main>
            #match greeting {
                Idle { <p>Waiting for a name.</p> }
                Loading { <p>Loading greeting…</p> }
                Ready(data) { <p>{data.message}</p> }
                Refreshing(data) { <p>{data.message}</p> }
                Failed(error) { <p role="alert">{error.message}</p> }
            }
        </main>
    }
}
```

The string `Greeting.get` selects a model and an SDK method. In `web/src/forest.schema.json`, the starter maps `Greeting` to the `greetings` path. The SDK requests `GET /api/greetings/Cedar`, then Noxid validates the response against `type Greeting` before the `Ready` branch reads `data.message`. The `cache 30s` clause lets Noxid reuse a fresh result for the same name.

For live edits, leave Go running and run `pnpm --dir web dev` in another terminal. Open the Vite URL. If the Go home page still shows the original form, rebuild with `pnpm --dir web build` and restart Go so it embeds the new page.

To use the same resource in an existing Noxid app, [install the SDK package](/docs/sdks/universal-sdk#generate-and-install-the-client) and copy the starter's `forest.schema.json` beside your entry file in `src/`. Build with `noxid vite` and Vite. Serve the API on the same origin or proxy `/api` to Forest. For a database-backed view, [load a list of public parks](/docs/sdks/universal-sdk#noxid) from a generated schema.

## Next.js

In an App Router project, put the [request function](#typescript) in `app/forest.ts` and this [Server Component](https://nextjs.org/docs/app/getting-started/fetching-data) in `app/page.tsx`. The Next.js server contacts Forest and sends the rendered greeting to the browser. The shared function requests fresh data with `cache: 'no-store'`.

```tsx
import { greeting } from './forest'

export default async function Page() {
  try {
    const message = await greeting('Cedar')
    return <main><h1>{message}</h1></main>
  } catch {
    return <main>Greeting unavailable. Try again shortly.</main>
  }
}
```

If the server can reach an internal hostname, use that URL in a server-only module. Browser components still need a public endpoint or a same-origin proxy.

## Nuxt

Save this as `app/pages/index.vue` in a Nuxt app that renders `<NuxtPage />`. [useFetch](https://nuxt.com/docs/4.x/api/composables/use-fetch) transfers the first response from server rendering to the client. The refresh button makes the next request in the browser. Both environments need to reach this URL.

```vue
<script setup lang="ts">
const { data, status, error, refresh } = await useFetch<{ message: string }>(
  'http://localhost:8080/api/greetings/Cedar'
)
</script>

<template>
  <main>
    <p v-if="error" role="alert">Greeting unavailable.</p>
    <p v-else role="status">{{ data?.message }}</p>
    <button :disabled="status === 'pending'" @click="refresh()">Refresh</button>
  </main>
</template>
```

## Angular

Add `provideHttpClient()` to the existing `providers` in `src/app/app.config.ts`, importing it from `@angular/common/http`. See [Angular's HTTP setup](https://angular.dev/guide/http/setup). Add this standalone component to the parent component's imports and use `<app-greeting />` in its template.

```ts
import { AsyncPipe } from '@angular/common'
import { HttpClient } from '@angular/common/http'
import { Component, inject } from '@angular/core'
import { catchError, map, of } from 'rxjs'

@Component({
  selector: 'app-greeting',
  standalone: true,
  imports: [AsyncPipe],
  template: '<p role="status">{{ message | async }}</p>',
})
export class GreetingComponent {
  readonly message = inject(HttpClient)
    .get<{ message: string }>('http://localhost:8080/api/greetings/Cedar')
    .pipe(map(data => data.message), catchError(() => of('Greeting unavailable.')))
}
```

## Svelte and SvelteKit

In SvelteKit, save the following [server load function](https://svelte.dev/docs/kit/load) in `src/routes/+page.server.ts`. This keeps the Forest URL on the server.

```ts
import type { PageServerLoad } from './$types'

export const load: PageServerLoad = async ({ fetch }) => {
  try {
    const response = await fetch('http://localhost:8080/api/greetings/Cedar')
    if (!response.ok) throw new Error('HTTP ' + response.status)
    const data = await response.json()
    return { message: String(data.message) }
  } catch {
    return { message: 'Greeting unavailable.' }
  }
}
```

Read the result in `src/routes/+page.svelte` with Svelte 5.

```svelte
<script lang="ts">
  import type { PageProps } from './$types'
  let { data }: PageProps = $props()
</script>

<p role="status">{data.message}</p>
```

For a browser-only Svelte app, put the [shared helper](#typescript) beside `App.svelte` and use `onMount` from `svelte` to populate the message.

```svelte
<script lang="ts">
  import { onMount } from 'svelte'
  import { greeting } from './forest'
  let message = $state('Loading…')
  onMount(() => {
    greeting('Cedar').then(value => message = value)
      .catch(() => message = 'Greeting unavailable.')
  })
</script>
<p role="status">{message}</p>
```

## Serve a built frontend from Forest

The checkout defaults to an 8 MiB copy limit for non-seekable files. Use `StaticConfig.MaxBufferedBytes` to adjust that limit. Files supporting `Seek` can stream directly. Embedded files served from an `embed.FS` reuse their computed digest. The Zstandard request decoder limits its window to 8 MiB independently of the middleware's wire and output limits.

When the Go server hosts your compiled SPA bundle alongside `/api`, mount the build output with `forest.MountStatic` and `forest.StaticConfig`. Safe defaults disable directory listings, block dot-prefixed paths such as `.env` and `.git`, resolve `index.html`, generate ETags for `304 Not Modified` checks and serve HTTP byte ranges. Configure `SPAPolicy.ExcludePrefixes` so unmatched API paths still return JSON `404` errors instead of `index.html`.

```go
// Requires Forest after v0.8.0.
package example

import (
	"io/fs"
	"strings"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/codec/brotli"
	"github.com/nuulabhq/goforest/codec/zstd"
)

func MountFrontend(app *forest.App, dist fs.FS) {
	// Optional negotiated Zstandard and Brotli output alongside gzip and deflate.
	// SSE, NDJSON, chunked no-transform streams and 206 byte ranges stay uncompressed.
	app.Use(forest.Compress(forest.CompressConfig{
		MinSize:  1024,
		Encoders: []forest.ResponseEncoder{zstd.Encoder(), brotli.Encoder()},
	}))

	forest.MountStatic(app.Router(), "/", dist, forest.StaticConfig{
		CacheControl:      "public, max-age=3600",
		IndexCacheControl: "no-cache",
		CachePolicy: func(relPath string, _ fs.FileInfo) string {
			if strings.HasPrefix(relPath, "assets/") {
				return "public, max-age=31536000, immutable"
			}
			return ""
		},
		SPA: &forest.SPAPolicy{
			Index:                 "index.html",
			ExcludePrefixes:       []string{"/api", "/webhooks"},
			ExcludeFileExtensions: true,
			RequireHTMLAccept:     true,
		},
	})
}
```

Use `HiddenFiles: forest.HiddenFilesForbidden` to answer dotfile requests with `403` instead of `404`, `AllowedHiddenPrefixes: []string{".well-known"}` for ACME or `security.txt`, `DirectoryListing: true` when an indexless directory should render an HTML listing and `DisableRanges: true` to advertise `Accept-Ranges: none`.

To accept compressed request payloads on specific routes without altering default JSON binding, attach `forest.Decompress` with separate wire and decoded byte limits. Set `PreserveRawBody: true`—or pair `forest.RawBody` + `webhook.VerifyGuard` + `forest.DecompressInterceptor`—so signed webhook handlers verify the exact wire bytes before decoding JSON.

## Configure browser access

The generated starter uses `forest.CORS(forest.DefaultCORSConfig())` for development. Before publishing a separate browser app, replace that entry in `app.Use` with the following middleware and supply your real frontend origin. An origin includes the scheme, host and any non-default port, with no path or trailing slash.

```go
forest.CORS(forest.CORSConfig{
    AllowOrigins: []string{"https://trails.example.com"},
    AllowMethods: []string{"GET", "POST", "OPTIONS"},
    AllowHeaders: []string{"Content-Type", "Authorization"},
}),
```

If the frontend and API share an origin, use relative paths and omit cross-origin access unless another browser client needs it. [CORS](https://developer.mozilla.org/en-US/docs/Web/HTTP/Guides/CORS) governs which responses browsers expose to scripts. Keep authorization checks in the API. For user authentication, see [the JWT starter](/docs/cli-deployment/starter-options#verify-a-jwt-login). Keep deployment tokens, signing keys and server API keys out of public frontend code.

## Troubleshoot a request

| Symptom | Check |
| --- | --- |
| The browser blocks a call that works with curl | Inspect the browser's `Origin` and the OPTIONS response. Match `localhost` and `127.0.0.1` exactly. Check whether an HTTPS page is calling an HTTP endpoint. |
| A page returns HTML instead of JSON | Inspect the request URL. A relative path on the frontend dev server needs a proxy for `/api`. |
| The request returns 404 | Include the global `/api` prefix and the controller's plural `greetings` path. |
| Server rendering succeeds but refresh fails | Verify the URL from the browser too. An internal hostname can resolve only inside a container network. |
| The UI falls back to a full page reload | For an embedded Vue or React project, rebuild `web/assets/app.js` and recompile Go. |

The [frontend directory](/docs#frontends) uses local icons from [Devicon](https://github.com/devicons/devicon/tree/v2.18.0) and [Simple Icons](https://simpleicons.org/). The logos identify their respective projects.
