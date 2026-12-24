# Compile on the build machine and cross-compile for the target: no Go build under emulation.
FROM --platform=$BUILDPLATFORM golang:1.21.6-alpine3.18 as builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

COPY go.mod go.sum ./

RUN go mod download && go mod verify

COPY . .

RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /app/nitroso-tin

FROM alpine:3.18

# hadolint ignore=DL3018
RUN apk add --no-cache tzdata ca-certificates && update-ca-certificates
WORKDIR /app
COPY --from=builder /app/nitroso-tin /app/nitroso-tin

ENTRYPOINT [ "/app/nitroso-tin" ]
CMD [ "cdc" ]