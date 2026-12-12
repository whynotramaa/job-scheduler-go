FROM mirror.gcr.io/library/golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/schedulerd ./cmd/worker ./cmd/jobctl \
 && CGO_ENABLED=0 go build -tags bench -trimpath -ldflags="-s -w" -o /out/ ./cmd/bench

FROM mirror.gcr.io/library/alpine:3
RUN adduser -D -u 10001 jobsched
COPY --from=build /out/ /usr/local/bin/
USER jobsched
ENTRYPOINT []
