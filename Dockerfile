FROM --platform=$BUILDPLATFORM golang:1.27 AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd cmd
COPY internal internal

ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/ecr-keeper ./cmd/ecr-keeper

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/ecr-keeper /ecr-keeper
USER 65532:65532

ENTRYPOINT ["/ecr-keeper"]
