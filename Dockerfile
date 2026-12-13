ARG GO_BUILD_IMAGE=golang:1.23.3-alpine
FROM ${GO_BUILD_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download github.com/lib/pq
COPY main.go ./
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /prices . && mkdir -p /runtime && mkdir -m 1777 /runtime/tmp

FROM scratch
ARG HTTP_PORT=8080
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /runtime/ /
COPY --from=build /prices /prices
USER 65532:65532
EXPOSE ${HTTP_PORT}
ENTRYPOINT ["/prices"]
