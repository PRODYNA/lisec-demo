# syntax=docker/dockerfile:1
FROM golang:1.27.5-alpine3.24 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=undefined
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-X main.version=${VERSION}" -o /product-frontend .

FROM alpine:3.25.1
COPY --from=build /product-frontend /product-frontend
# Unprivileged user (the distroless "nonroot" UID).
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/product-frontend"]
CMD ["service"]
