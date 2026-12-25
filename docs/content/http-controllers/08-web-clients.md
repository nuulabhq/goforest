# Connect more web frameworks

Fetch the same Forest greeting from a page, a route loader or a browser component.

[Start the Forest API](/docs/http-controllers/frontends#start-the-api), then open `http://localhost:8080/api/greetings/Cedar`. A successful request returns `{"message":"Timber, Cedar! Welcome to Forest."}`. Substitute a reachable HTTPS API origin when deploying. In a server loader, `localhost` refers to the frontend server. In a browser, it refers to the visitor's computer.

For Astro through Alpine, copy this shared helper into the file named in your section. It checks the HTTP status and response shape, limits the wait to five seconds, and provides fallback text for a failed request. The htmx and jQuery examples stand alone.

```js
export async function greeting() {
  try {
    const response = await fetch('http://localhost:8080/api/greetings/Cedar', {
      signal: AbortSignal.timeout(5000)
    })
    if (!response.ok) throw new Error(String(response.status))
    const body = await response.json()
    if (typeof body?.message !== 'string') throw new Error('Invalid greeting')
    return body.message
  } catch {
    return 'Greeting unavailable.'
  }
}
```

## Astro

Save the [helper](/docs/http-controllers/web-clients) as `src/forest.ts`. In `src/pages/cedar.astro`, [fetch in the component script](https://docs.astro.build/en/guides/data-fetching/) and render the string into the initial HTML.

```astro
---
import { greeting } from '../forest'
const message = await greeting()
---
<p>{message}</p>
```

For a static build, Forest must be reachable during the build. If the build embeds the fallback, rebuild after restoring the API. Use on-demand rendering for a fresh request on each visit.

## Solid

Save the [helper](/docs/http-controllers/web-clients) as `src/forest.js`. In `src/App.jsx`, a [Solid resource](https://docs.solidjs.com/solid-start/v1/building-your-application/head-and-metadata) tracks the request. The loading text disappears when the promise settles.

```jsx
import { createResource } from 'solid-js'
import { greeting } from './forest'

export default function App() {
  const [message] = createResource(() => greeting())
  return <p role="status">{message.loading ? 'Loading…' : message()}</p>
}
```

## Preact

Put the [helper](/docs/http-controllers/web-clients) in `src/forest.js`. Render this component from `src/Greeting.jsx`. The [effect cleanup](https://preactjs.com/guide/v11/hooks/) prevents a late response from updating a component that has left the page.

```jsx
import { useEffect, useState } from 'preact/hooks'
import { greeting } from './forest'

export default function Greeting() {
  const [message, setMessage] = useState('Loading…')
  useEffect(() => {
    let active = true
    greeting().then(text => { if (active) setMessage(text) })
    return () => { active = false }
  }, [])
  return <p role="status">{message}</p>
}
```

## Qwik

Save the [helper](/docs/http-controllers/web-clients) as `src/forest.ts`. In `src/routes/cedar/index.tsx`, export a [Qwik City route loader](https://qwik.dev/docs/route-loader/) so the server fetches the greeting before rendering the page.

```tsx
import { component$ } from '@builder.io/qwik'
import { routeLoader$ } from '@builder.io/qwik-city'
import { greeting } from '../../forest'

export const useGreeting = routeLoader$(() => greeting())

export default component$(() => {
  const message = useGreeting()
  return <p>{message.value}</p>
})
```

## Remix and React Router

Put the [helper](/docs/http-controllers/web-clients) in `app/forest.js` and use the following in `app/routes/cedar.jsx`. For [React Router framework mode](https://reactrouter.com/start/framework/data-loading), register that route in `app/routes.ts` with `route('cedar', 'routes/cedar.jsx')`. For [Remix v2](https://v2.remix.run/docs/route/loader/), import `useLoaderData` from `@remix-run/react` instead.

```jsx
import { useLoaderData } from 'react-router'
import { greeting } from '../forest'

export async function loader() {
  return { message: await greeting() }
}

export default function Cedar() {
  const { message } = useLoaderData()
  return <p>{message}</p>
}
```

## Gatsby

Put the [helper](/docs/http-controllers/web-clients) in `src/forest.js`. In `src/pages/cedar.jsx`, load data [in the browser](https://www.gatsbyjs.com/docs/conceptual/data-fetching/) when a visitor clicks the button. The generated site can build while the API is offline.

```jsx
import React, { useState } from 'react'
import { greeting } from '../forest'

export default function Cedar() {
  const [message, setMessage] = useState('')
  async function load() {
    setMessage('Loading…')
    setMessage(await greeting())
  }
  return (
    <main>
      <button onClick={load} disabled={message === 'Loading…'}>Greet Cedar</button>
      <p role="status">{message}</p>
    </main>
  )
}
```

## Ember

Save the [helper](/docs/http-controllers/web-clients) in `app/utils/forest.js`. Return its promise from [the model hook](https://guides.emberjs.com/release/routing/specifying-a-routes-model/) in `app/routes/index.js`. Ember waits for the message before rendering the index template.

```js
import Route from '@ember/routing/route'
import { greeting } from '../utils/forest'

export default class IndexRoute extends Route {
  model() {
    return greeting()
  }
}
```

In `app/templates/index.gjs` use `<template><p>{{@model}}</p></template>`. If the project uses `index.hbs`, put `<p>{{@model}}</p>` in that file.

## Lit and Web Components

In a project with `lit` installed, put the [helper](/docs/http-controllers/web-clients) in `src/forest.js` and import the following module once from your browser entry point. Place `<forest-greeting></forest-greeting>` anywhere on the page. Updating [reactive state](https://lit.dev/docs/components/properties/) after the first render refreshes the element.

```js
// src/forest-greeting.js
import { LitElement, html } from 'lit'
import { greeting } from './forest'

class ForestGreeting extends LitElement {
  static properties = { message: { state: true } }

  async firstUpdated() {
    this.message = await greeting()
  }

  render() {
    return html`<p role="status">${this.message ?? 'Loading…'}</p>`
  }
}

customElements.define('forest-greeting', ForestGreeting)
```

## Alpine

With `alpinejs` installed, put the [helper](/docs/http-controllers/web-clients) in `src/forest.js`. Register this data component in `src/main.js` before calling `Alpine.start()`. The component's [init method](https://alpinejs.dev/directives/init) runs when Alpine discovers the element.

```js
import Alpine from 'alpinejs'
import { greeting } from './forest'

Alpine.data('cedar', () => ({
  message: 'Loading…',
  async init() {
    this.message = await greeting()
  }
}))

Alpine.start()
```

Add `<p x-data="cedar" x-text="message" role="status"></p>` to the page. Using `x-text` displays the message as text, including any angle brackets in a visitor's name.

## htmx

[htmx swaps HTML fragments](https://htmx.org/docs/). Keep the JSON endpoint for other clients and add this route inside the existing `func (c *Controller) Routes(r *forest.Router)` in `modules/greeting/greeting.go`. Import the standard library package `"html"`. Escape the greeting before inserting it into the HTML fragment.

```go
r.GET("/fragment/:name", func(ctx *forest.Ctx) error {
    name := ctx.Param("name")
    if len([]rune(name)) < 2 {
        return forest.BadRequest("use at least two characters")
    }
    message := html.EscapeString(c.svc.Hello(name))
    return ctx.HTML(200, "<span>"+message+"</span>")
})
```

Restart Forest. Serve this page from the same origin as the API, or proxy `/api` to Forest. With htmx 2 loaded, click the button to request the fragment. Handle [request failures](https://htmx.org/events/) on the button so visitors can retry.

```html
<button id="ask" hx-get="/api/greetings/fragment/Cedar"
        hx-target="#reply" hx-request='{"timeout":5000}'>Greet Cedar</button>
<p id="reply" role="status"></p>
<script>
  const ask = document.getElementById('ask')
  function failed() {
    document.getElementById('reply').textContent = 'Greeting unavailable.'
  }
  ask.addEventListener('htmx:responseError', failed)
  ask.addEventListener('htmx:sendError', failed)
  ask.addEventListener('htmx:timeout', failed)
</script>
```

## jQuery

With the full jQuery build loaded, put this snippet after the target paragraph. [jQuery's JSON helper](https://api.jquery.com/jQuery.getJSON/) parses the response. Use `.text()` to display the greeting safely.

```html
<p id="greeting" role="status">Loading…</p>
<script>
  const target = $('#greeting')
  $.getJSON('http://localhost:8080/api/greetings/Cedar')
    .done(data => target.text(
      typeof data?.message === 'string' ? data.message : 'Greeting unavailable.'
    ))
    .fail(() => target.text('Greeting unavailable.'))
</script>
```

To check the failure path, change `Cedar` to `C` in the jQuery request. The starter requires at least two characters. Expect HTTP `422` in the browser's Network tab and “Greeting unavailable.” on the page. Restore `Cedar` and reload to see the greeting.
