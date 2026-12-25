# How Forest’s documentation compares

Baseline review of the local Forest 0.5.0 source tree, 23 December 2026

For the subsequent chapter rewrite, see the [20-framework comparison and verification results](framework-docs-review.md).

> This review describes the site **before** the documentation update. See the new [tutorial](content/17-learn.md), [troubleshooting](content/18-troubleshooting.md), [upgrades](content/19-upgrading.md), [compatibility matrix](content/20-compatibility.md), [API generator](scripts/catalog.go) and [regression checks](tests/).

**Forest is strong at helping someone explore the framework. It is less reliable when someone needs to copy a command, look up one API, or upgrade an existing service.** The biggest improvement would be to connect the guides and playgrounds to the same code the team tests.

This review samples documentation from **21 language ecosystems and nine frameworks**. It compares tasks readers perform, including their first run, finding a symbol, diagnosing a failure, and upgrading. The sample includes SQL through PostgreSQL and C and C++ through Microsoft’s documentation. It supports a qualitative comparison of documentation practices. There is no industry ranking, usability study, or runtime performance comparison behind it.

## What a reader can do today

| Reader’s task | Forest today | Assessment |
| --- | --- | --- |
| Find a topic | 16 guides across 10 groups, a park map, full-text search, guide navigation and a section outline | Strong. A visitor can start from a concept, a keyword or a visual landmark. Keep standard topic names visible alongside the park names. |
| Follow a first example | Getting Started covers modules, request validation, HTTP output and project layout. The complete example ran locally. | Good foundation. The first working endpoint comes after a lot of conceptual material. Give newcomers one short path to their first response. |
| Read on a phone | All 32 tables reflow into labeled records when the article gets narrow. A sticky section menu follows the current heading. | Strong after the layout fixes. Keep the mobile tests in the release process. |
| Look up a method | The 142 Go snippets show usage. None of the 25 links in the guide bodies goes straight to a package reference, source file, or playground. | Behind the Go and Python references. Readers still have to find signatures, defaults, errors and examples themselves. |
| Experiment | Four playgrounds cover data access, resilience, AI and project scaffolding. There are 23 example applications with test files. | A distinctive strength with a trust problem. Some generated examples disagree with the actual Go APIs. |
| Diagnose and upgrade | Guides include operational topics, but the guide catalog has no dedicated troubleshooting index, upgrade path, or version selector. | Behind NestJS, Laravel and Django. Start with the errors real readers can encounter today. |

## What I verified

- **Guide coverage.** Parsed the Markdown in [content](content/) with the site's Marked parser. The 16 guides contain 215 second- and third-level headings, 32 tables with 179 data rows, 142 Go blocks, and 19 shell blocks. All 16 contain Go code. Eleven link to another guide in the body. Five rely on site navigation alone. Those link counts exclude the sidebar, generated previous/next links and homepage.
- **Search.** Queried the local search API using each of the 215 section titles and checked the returned URLs against the generated pages. The target ranked first for 213 queries and second for two ambiguous titles, “Drivers” and “Best Practices”. This tests exact titles. It does not predict search quality for unfamiliar terms or natural-language questions.
- **Mobile and desktop.** Checked all 565 data cells in Chromium and WebKit at 12 viewport widths from 320 to 1680 CSS pixels. Checked header labels, column counts, scrollable width and the last column. The menu contains 215 section destinations and 16 overview links. These were browser-engine tests, with no physical iPhone test.
- **Working code.** Only two Go blocks contain both `package main` and `func main`. Both built against this checkout after the [tracing example](content/12-observability-benchmarks.md) was corrected. I ran them on temporary loopback ports. The [greeting service](content/01-getting-started.md) returned the documented 200 and 422 responses, and the tracing app returned 200 from `/api/traces`. The other 140 blocks are fragments by this measure. They have not all been compiled.
- **Examples.** Each of the 23 [example folders](../examples/) has a main program and at least one test file. [CI](../.github/workflows/ci.yml) runs the examples and framework suites. I did not rerun all 23 applications or connect to external databases for this review.

## Where Forest still loses readers

1. **A copied command fails.** The [CLI playground](app/components/PlaygroundCli.vue) adds `--orm=postgres`, `--graphql`, `--auth=passport`, `--mcp` and `--resilience`. Running the default command with the CLI built from this checkout produced `unknown flag: --orm`. [The CLI](../cmd/forest/main.go) registers only `--module` as a project-specific option. Its generated module also pins Forest v0.1.0 while [the source](../version/version.go) identifies itself as 0.5.0. Decide which release scaffolding should target, then test the exact copied command and generated project.
2. **The ORM playground and real API differ.** [The generated Go](app/components/PlaygroundOrmLakes.vue) uses `orm.From[Event]`, `orm.Desc("created_at")` and a package-level `orm.Stream`. Compare the actual [query builder](../orm/query.go) and [stream method](../orm/stream_scopes.go). The equivalent sequence starts with `orm.Query[Event](eng)`, orders with `OrderBy("created_at", orm.Desc)` and iterates `q.Stream(ctx)`. Compile generated Go in a fixture with a declared model and engine. Label simulations clearly.
3. **Version and entry-point drift is visible outside the site.** The [repository README](../README.md) still links to a missing static viewer and describes 14 guides and port 4173. This checkout has 16 guides and serves Nuxt on 4500. The [guide to local commands](content/13-cli-deployment.md) now follows the [Makefile](../Makefile). Keep advertised release numbers, minimum Go versions and entry links together in a release check.
4. **Support levels need precision.** The [data guide](content/16-databases-datalakes-nosql.md) now distinguishes 21 SQL dialects, eight HTTP query engines, an Iceberg catalog client, seven document stores, and an InfluxDB client. A SQL dialect alone says little about driver installation, authentication or tested features. Publish one tested operation, driver requirement and limitation for each integration.

## Lessons from language documentation

Each comparison cites the specific material reviewed. The last column describes a change Forest could make.

| Documentation | Practice worth borrowing | Application to Forest |
| --- | --- | --- |
| [Go tutorial](https://go.dev/doc/tutorial/getting-started), [testable examples](https://go.dev/blog/examples) and [Go packages](https://pkg.go.dev/net/http) | A short runnable introduction, versioned package pages and examples that can be checked by the test runner | Put an executable example and a signature link beside each important exported API. |
| [Rust](https://doc.rust-lang.org/book/ch02-00-guessing-game-tutorial.html) and [Swift](https://github.com/swiftlang/swift-book/blob/main/TSPL.docc/GuidedTour/GuidedTour.md) | Rust develops a working project in stages. Swift’s tour source includes explicit tests for its samples. | Develop the same small service through routing, storage and tests, with executable checkpoints. |
| [Python](https://docs.python.org/3/), [PHP](https://www.php.net/manual/en/) and [Ruby](https://www.ruby-lang.org/en/documentation/) | Distinct entry points for learning, installation and reference lookup | Offer Learn, Guides and API Reference routes. Keep the park as a second way to explore the same material. |
| [JavaScript on MDN](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Guide) and [TypeScript](https://www.typescriptlang.org/docs/handbook/intro.html) | A concept guide and a separate reference serve different levels of detail. | Explain why to use injection in the guide. Link to exact provider lifetimes, options and errors in the reference. |
| [Java](https://dev.java/learn/) and [C#](https://learn.microsoft.com/en-us/dotnet/csharp/) | Organized paths for first steps, tools, code samples and experienced users | Add a short path for someone bringing an existing Go HTTP service into Forest. |
| [Kotlin](https://kotlinlang.org/docs/kotlin-tour-welcome.html) and [Dart](https://dart.dev/language) | Browser-based learning in Kotlin and concise feature samples in Dart | Connect playground state to a specific section and show input, output and the exact code to reproduce it. |
| [C](https://learn.microsoft.com/en-us/cpp/c-language/?view=msvc-170) and [C++](https://learn.microsoft.com/en-us/cpp/cpp/?view=msvc-170) | Build tools, language details and implementation-specific information have dedicated homes. | Separate Go requirements, Forest behavior, and driver-specific prerequisites for each integration. |
| [Lua](https://www.lua.org/manual/5.4/), [Zig](https://ziglang.org/documentation/master/) and [Julia](https://docs.julialang.org/en/v1/) | Navigable reference manuals, tool commands and indexed language or library topics | Give each package a consistent page covering constructors, methods, defaults, lifecycle and failure cases. |
| [Elixir](https://hexdocs.pm/elixir/introduction.html) and [Scala](https://docs.scala-lang.org/scala3/book/introduction.html) | Elixir checks the installed runtime early. Scala separates editions and provides a migration path. | Show the tested Go and Forest versions beside each command and add release-to-release migration examples. |
| [R](https://cran.r-project.org/manuals.html) and [SQL with PostgreSQL](https://www.postgresql.org/docs/current/tutorial.html) | Release-specific material distinguishes current, development and older versions. | Tell readers which release a guide applies to and preserve links to previous versions. |

## Lessons from framework documentation

| Documentation | Relevant benchmark | Next improvement |
| --- | --- | --- |
| [NestJS first steps](https://github.com/nestjs/docs.nestjs.com/blob/master/content/first-steps.md) and [common errors](https://github.com/nestjs/docs.nestjs.com/blob/master/content/faq/errors.md) | A starter project plus error-specific explanations | For a missing provider, show the actual Forest message, offending module, fix and a test. |
| [Next.js](https://nextjs.org/docs/app/getting-started/project-structure) and [Nuxt](https://nuxt.com/docs/4.x/directory-structure/app/pages) | Files and folders are tied to observable runtime behavior. | Show how the scaffold becomes a running route, including what must be registered in Go. |
| [Laravel](https://laravel.com/docs/13.x/upgrade) and [Rails](https://guides.rubyonrails.org/) | Upgrade guidance and readily selectable versions | Add breaking changes, affected APIs, before-and-after snippets and a verification command for each release. |
| [Django](https://docs.djangoproject.com/en/stable/) and [Spring Boot](https://docs.spring.io/spring-boot/reference/) | The first application has a clear path into deeper guides and reference material. | Link each tutorial step to a tested example, API entry and next task. |
| [FastAPI](https://fastapi.tiangolo.com/tutorial/first-steps/) and [Fastify](https://fastify.dev/docs/latest/Guides/Getting-Started/) | A working HTTP application ties the text directly to runtime behavior and reference material. | Show the Forest request, expected JSON, validation failure, integration test and generated OpenAPI operation together. |

## Recommended release priorities

1. **Make copied commands trustworthy.** Test both main programs, the CLI playground’s default and custom commands, and each ORM generation mode in CI. A published command should work in an empty temporary directory with the documented prerequisites.
2. **Connect the existing material.** For each guide, link to the relevant example code, runnable test, package reference, and playground where one exists. Start with ORM, HTTP and dependency injection.
3. **Add a maintenance path.** Publish a compatibility table and an upgrade guide. Index common errors by their actual text. Verify that old section links and bookmarked examples still resolve after releases.
