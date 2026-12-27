package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func (p projectOptions) addFrontend(files map[string]string) error {
	assets := map[string]string{
		"web/assets/site.css": "site.css",
		"web/index.html":      "index.html",
	}
	if p.Frontend == "noxid" {
		for _, file := range []string{"package.json", "vite.config.js", "noxid.js"} {
			assets["web/"+file] = "noxid/" + file
		}
		for _, file := range []string{"App.nox", "forest.schema.json"} {
			assets["web/src/"+file] = "noxid/" + file
		}
		files[".gitignore"] += "web/.noxid/\nweb/assets/dist/\n"
	} else if p.HasBundle() {
		entry := "vue.js"
		deps := map[string]string{"vue": "3.5.39"}
		if p.Frontend == "react" {
			entry = "react.jsx"
			deps = map[string]string{"react": "19.2.3", "react-dom": "19.2.3"}
		}
		assets["web/src/"+entry] = entry
		assets["web/src/request.js"] = "request.js"
		pkg, err := json.MarshalIndent(map[string]any{
			"private":         true,
			"scripts":         map[string]string{"build": "esbuild src/" + entry + " --bundle --minify --outfile=assets/app.js"},
			"dependencies":    deps,
			"devDependencies": map[string]string{"esbuild": "0.27.2"},
		}, "", "  ")
		if err != nil {
			return err
		}
		files["web/package.json"] = string(pkg) + "\n"
		// esbuild ships a native binary through an optional dependency.
		files["web/pnpm-workspace.yaml"] = "allowBuilds:\n  esbuild: false\n"
	}
	replace := strings.NewReplacer("PROJECT_TITLE", p.Title(), "PROJECT_NAME", p.Name, "FOREST_PORT", strconv.Itoa(p.Port))
	for path, source := range assets {
		body, err := starterTemplates.ReadFile("templates/web/" + source)
		if err != nil {
			return err
		}
		files[path] = replace.Replace(string(body))
	}
	return nil
}

func (p projectOptions) deploymentFiles() map[string]string {
	var image strings.Builder
	if p.HasBundle() && p.Frontend != "noxid" {
		image.WriteString(`FROM node:24-alpine AS web
WORKDIR /ui
COPY web/ .
RUN npm install --global pnpm@12.29.0 && \
    if [ -f pnpm-lock.yaml ]; then pnpm install --frozen-lockfile; else pnpm install; fi && \
    pnpm build

`)
	}
	image.WriteString(`FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
`)
	if p.Frontend == "noxid" {
		image.WriteString("RUN test -s web/assets/dist/index.html || (echo 'Build Noxid first with pnpm --dir web build' >&2 && exit 1)\n")
	} else if p.HasBundle() {
		image.WriteString("COPY --from=web /ui/assets/app.js ./web/assets/app.js\n")
	}
	fmt.Fprintf(&image, `RUN mkdir /data && CGO_ENABLED=0 go build -mod=readonly -trimpath -o /server .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build --chown=65532:65532 /data /data
COPY --from=build /server /server
USER 65532:65532
EXPOSE %d
ENTRYPOINT ["/server"]
`, p.Port)

	compose := fmt.Sprintf("services:\n  app:\n    build: .\n    ports:\n      - \"127.0.0.1:%d:%d\"\n", p.Port, p.Port)
	if p.Auth != "none" {
		compose += "    env_file: [.env]\n"
	}
	compose += fmt.Sprintf("    environment:\n      PORT: %q\n", fmt.Sprint(p.Port))
	switch p.Database {
	case "sqlite":
		compose += "      DATABASE_URL: file:/data/forest.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)\n    volumes:\n      - trails:/data\nvolumes:\n  trails:\n"
	case "postgres", "mysql":
		compose += "      DATABASE_URL: ${DATABASE_URL:?Set DATABASE_URL to a database reachable from the container}\n"
	}
	ignore := ".git\n.env*\n**/.env*\n.forest\nbin\n*.db*\nweb/node_modules\nweb/assets/app.js\n"
	if p.Frontend == "noxid" {
		ignore += "web/.noxid\n"
	}
	return map[string]string{"Dockerfile": image.String(), "compose.yaml": compose, ".dockerignore": ignore}
}
