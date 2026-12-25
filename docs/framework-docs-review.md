# How Forest teaches a working service

This review compares 20 official documentation sets and the local GoFlow guides. The sample includes web frameworks, two ORMs and three AI or workflow SDKs. Laravel’s [Go documentation](https://laravel.com/go/docs/main/installation) and PHP manual are separate entries because they teach different application models. The review follows a reader trying to start an application, choose an API, see what happens on the wire and diagnose a failure. It samples the pages linked below. It does not rank entire frameworks or measure developer satisfaction.

For a capability-by-capability review, see the [Laravel for Go feature inventory](laravel-go-feature-audit.md). It separates first-party APIs, partial support, examples and missing functionality across the Go manual.

## What was getting in the way

Forest already had a searchable API reference, version archives, task directories, an example browser and runnable tests. A reader arriving at a particular feature still had to extract application code from a testing fixture. Of 103 original chapters, 98 contained Go. In 94 the first Go block was a test. In 86 every Go block was a test. The AI overview offered eight top-level subjects but just one Go block. The first onboarding path assumed a local checkout, and the page-turn order differed from the sidebar.

The most useful comparison is [GoFlow’s agent guide](../reference/goflow/docs/content/docs/guide/agents.mdx). It teaches construction and execution, then the loop, limits, results, hooks, memory, streaming and concurrency. Its [guide directory](../reference/goflow/docs/content/docs/guide/meta.json) also separates the SDK, providers, workflows and operations. Forest can teach the same decisions using its own code. GoFlow’s product-specific factory and hosted infrastructure pages do not by themselves establish equivalent features in Forest.

## What changed

- A new reader can [start with one file](content/01-getting-started.md), inspect the response and validation failure, then introduce a feature module. The [trail log](content/17-learn.md) carries one application from an empty list to tests and a generated contract.
- A developer implementing a feature sees the service code first. The [AI overview](content/10-ai-workflows-mcp.md) follows a ranger’s request. The [MCP server chapter](content/ai-workflows-mcp/40-mcp-server.md) runs a server and a separate client. The [agent chapter](content/ai-workflows-mcp/20-agents.md) explains what the agent can see, how to bound a turn and how to recover from a failure.
- A database user can start at the [operation they need](content/04-orm-data.md) and use [compatibility evidence](content/20-compatibility.md) to distinguish generated SQL, fixture-backed requests and actual database runs.
- An operator can [follow one trace ID](content/observability-benchmarks/04-observe.md), [investigate a timeout](content/troubleshooting/03-timeouts.md) or [rehearse a rollback](content/upgrading/01-rehearsal.md). The examples now include actual terminal requests for [an approval](content/examples/01-refund-approval.md), [an import](content/examples/02-etl-pipeline.md) and [tenant isolation](content/examples/03-timberdesk.md).
- The existing groups, trail identities and illustrations stay in place. Long chapter lists use the existing disclosure and shortcut patterns. Diagrams use the built-in renderer. Previous and Next now follow the sidebar sequence in the current manual. Package notes link directly to the matching task chapter where one exists. The sidebar filter includes the chapter summaries.

## What the 20 guides teach

| Official page | How the page organizes instruction | Application to Forest |
| --- | --- | --- |
| [Nuxt 4](https://nuxt.com/docs/4.x/getting-started/data-fetching) | Data fetching starts with the lifecycle problem. It then compares the three common ways to request data. | Give readers a choice between a direct record lookup, retrieval and a tool call before asking them to pick a model. |
| [Next.js](https://nextjs.org/docs/app/getting-started/project-structure) | The project structure page starts with file roles, then explains how to organize a larger app. | Follow a URL from the application prefix to the generated module, controller and service. Change a service and check the response. |
| [NestJS](https://github.com/nestjs/docs.nestjs.com/blob/master/content/controllers.md) | Controllers start with routing, then introduce request inputs, handler results and more specific behaviors. | Begin with a mounted typed endpoint. Keep binding, validation, versioning and OpenAPI individually addressable. |
| [Laravel 13 for PHP](https://laravel.com/docs/13.x/eloquent) | Eloquent groups operations by what happens to a model. Scopes, events, deletion and restoration have their own sections. | Give writes, conflict handling, hooks, deletion and recovery dedicated examples. Explain what happens to stored rows. |
| [Laravel for Go](https://laravel.com/go/docs/main/lifecycle) | The lifecycle page orders the explanation around startup, handling a request and shutting down. | Separate registration at startup from per-request execution and link to the conditions that stop a request early. |
| [Django 6](https://docs.djangoproject.com/en/6.0/) | The index distinguishes tutorial, task, topic and reference material. It also clusters links by system layer. | Use the existing Learn tutorial, task chapters, generated symbol pages and example source as distinct entry points. |
| [Ruby on Rails](https://guides.rubyonrails.org/getting_started.html) | The getting-started guide evolves one application through generation, routing and successive feature changes. | Keep the same trail records and paths as readers add filtering, pagination and persistent storage. |
| [FastAPI](https://fastapi.tiangolo.com/tutorial/first-steps/) | The first steps put an executable server, a request, the generated API and the line-by-line explanation together. | Show a successful response, two validation failures, the local explorer and the OpenAPI JSON for the same route. |
| [Fastify](https://fastify.dev/docs/latest/Guides/Getting-Started/) | A minimal server precedes plugins, route registration and migration to a larger project structure. | Move the formatting decision into a reusable service only after the single-file endpoint works. |
| [Spring](https://spring.io/guides/gs/rest-service) | The REST guide identifies what to build, prerequisites, the files to edit, how to run it and what to test. | Document the finished tutorial alongside its incremental edits and run the extracted programs against real HTTP connections. |
| [Gin](https://gin-gonic.com/en/docs/quickstart/) | The quickstart initializes a Go module, runs a small API and gives a standard library example. | Make a clean directory the first path. Preserve a separate way to mount the same application in an existing Go server. |
| [Echo](https://echo.labstack.com/guide/quickstart/) | Requirements, installation, a single route and further learning appear in sequence. | Keep CLI installation optional and place follow-up chapters after the working introductory programs. |
| [Encore for Go](https://encore.dev/docs/go/primitives/apis) | API declarations are tied to exposure, the gateway, HTTP behavior and the generated contract. | Distinguish a public path from a source declaration and check endpoints and schemas over HTTP. |
| [Fiber](https://docs.gofiber.io/guide/routing/) | The routing guide uses route anatomy to explain handler choice, matching and path behavior. | Use a single route and three requests to distinguish a missing prefix, invalid input and successful execution. |
| [Hono](https://hono.dev/docs/getting-started/basic) | The basic guide builds from responses through middleware, then explains runtime adapters. | Explain how requests flow through guards and handlers before readers add a transport or mount another server. |
| [GORM](https://gorm.io/docs/query.html) | The query guide pairs method calls with SQL, destination types and missing-record behavior. | Show what a query returns, the generated statement and argument order. State when executing on a live database matters. |
| [Prisma ORM](https://www.prisma.io/docs/orm/prisma-client/queries/crud) | CRUD groups one-record and bulk operations and calls out connector-dependent behavior. | Split single writes from batches and upserts. Keep backend evidence separate from general query examples. |
| [Vercel AI SDK](https://ai-sdk.dev/docs/ai-sdk-core/generating-text) | One page compares generating a complete response with consuming a stream, including completion and error handling. | Show a complete generation, server streaming and a consumer that handles completion and cancellation. |
| [Temporal Go SDK](https://docs.temporal.io/develop/go) | The guide introduces the roles of workflows, activities and workers before linking to features and samples. | Make dispatch, queued jobs and worker completion independently observable in a running import. |
| [Mastra](https://mastra.ai/docs/agents/overview) | The agent overview starts with when to use an agent, builds one, calls it, then introduces extensions and coordination. | Put a single bounded tool call before multi-agent coordination. Show how to observe the loop, test failure and add approval. |

## Measuring the rewrite

| Measure | Before | Revised |
| --- | ---: | ---: |
| Guides | 20 | 20 |
| Chapters | 103 | 125 |
| Chapters containing Go | 98 | 120 |
| Chapters opening their Go examples with a test | 94 | 0 |
| Chapters where every Go example is a test | 86 | 0 |
| Chapters containing a standalone application package | 0 | 116 |
| Chapters containing a test | 96 | 102 |
| Chapters with a shell example | 64 | 83 |
| Chapters with a diagram | 1 | 19 |
| Go blocks in the AI overview | 1 | 20 |
| Go blocks across the 38 AI chapters | 42 | 157 |

The original and revised inventories are snapshots of the working manual before and after this pass. The initial inventory already included the 103 chapters. The published v0.5.0 tag predates that split. For context, 26 of the 39 local GoFlow guide files use Mermaid. Forest now includes 21 diagrams across the two overviews and 19 chapters. They focus on branching, ownership, protocol exchange and recovery.

The [content audit](scripts/audit-content.mjs) uses the same Markdown lexer as the site. Run `node scripts/audit-content.mjs` from `docs` or pass a path to a saved copy of `content`. Chapter counts exclude the 20 overview pages. A test is a fenced Go block with a top-level `func Test…`. A standalone package has a package declaration and no test function. A package can be an importable service or an executable. Multi-step edits and shell workflows are counted separately from packages. These measurements check structure. They cannot establish whether an explanation is clear.

## What ran successfully

- Both the checkout and an isolated module requiring Forest v0.5.0 compiled 136 standalone application examples. The 104 test blocks produced 105 passing top-level tests in each run. The queue lease and connection checks used a temporary PostgreSQL server. A separate Redis adapter check used an emulator.
- The greeting tutorial ran in an empty module before and after extracting the service. Two actual Go processes exchanged the MCP initialization, discovery and call messages. The valid lookup and missing-record cases both matched the guide.
- The 20 ORM chapter examples were exercised against disposable PostgreSQL with pgvector. The [join walkthrough](content/orm-data/08-joins.md) shows how to sort by output aliases because the current ORM can lose a column qualifier in an ordering expression.
- Production checks covered 145 current guide pages in Chromium and WebKit at widths of 375, 768 and 1360 pixels. Both themes rendered the 21 diagrams. The table checks covered 124 tables and 1,738 cells. Release, search and link checks covered five versions, 215 original bookmarks, 1,828 queries and 1,350 links.
- These are results for this revision. The [contributor guide](README.md) lists repeatable test commands. The full live database walkthroughs and fresh-directory checks were also run separately during the review.

## Where Forest still needs evidence

**Integration coverage.** The local examples let a reader see failure and recovery without a provider account. A fake model or a local HTTP fixture cannot establish a hosted provider’s current defaults, production latency, rate limits or billing. The backend matrix should continue to identify exactly which operations ran and where.

**Page weight.** Nuxt’s development server reported a 226 kB hydration payload for the expanded AI overview. That figure describes serialized page data in development. Actual transfer time and interaction latency depend on the deployed build, device and connection. Check a production build on a throttled mobile connection before deciding which data to defer.

**Navigation with new users.** An automated test can verify that a link resolves and a submenu opens. A useful next study would ask first-time Go developers to run a route, diagnose a 422 and register an MCP tool using only the public docs. Record where they first need help. There is no user-study evidence for a claim that Forest leads every framework.

**Release drift.** Keep the tagged-module test alongside working-tree checks. For each new public behavior, add an example that shows an observable result and an error. The [contributor instructions](README.md) describe how to test examples, bookmarks, search and responsive layouts. The current improvements fit the existing groups. No additional artwork or navigation category is needed for these tasks.
