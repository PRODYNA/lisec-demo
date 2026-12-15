# syntax=docker/dockerfile:1
FROM golang:1.27.5-alpine3.24 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=undefined
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-X main.version=${VERSION}" -o /seed .

FROM alpine:3.25.0
COPY --from=build /seed /seed
# Unprivileged user (the distroless "nonroot" UID).
USER 65532:65532
ENTRYPOINT ["/seed"]
CMD ["service"]
