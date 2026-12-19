# The Go SDK's conformance client of Agones for the deprecated Beta calls
# (test/sdk/go/beta), unchanged. Agones runs it as GO_SDK_BETA=true.
FROM golang:1.27.4 AS build
ARG agones=third_party/agones
WORKDIR /agones
COPY ${agones}/go.mod ${agones}/go.sum ./
COPY ${agones}/vendor vendor
COPY ${agones}/pkg pkg
COPY ${agones}/sdks/go sdks/go
COPY ${agones}/test/sdk/go test/sdk/go
RUN CGO_ENABLED=0 go build -mod=vendor -o /client ./test/sdk/go/beta

FROM scratch
COPY --from=build /client /client
ENTRYPOINT ["/client"]
