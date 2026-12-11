FROM golang:1.27.5 AS build
WORKDIR /build
# The image is Linux-only: project_other.go (the non-Linux stub) is not built.
COPY main.go project_linux.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /halvo-test-server main.go project_linux.go

FROM scratch
COPY --from=build /halvo-test-server /halvo-test-server
ENTRYPOINT ["/halvo-test-server"]
