FROM node:26-alpine AS web
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY api/openapi.yaml api/openapi.yaml
COPY api/signer/openapi.yaml api/signer/openapi.yaml
COPY tsconfig.json vite.config.ts playwright.config.ts ./
COPY web web
RUN npm run build

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /prospector ./cmd/prospector

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /prospector /prospector
ENV PORT=8080 TZ=Europe/London
EXPOSE 8080
ENTRYPOINT ["/prospector", "serve"]
