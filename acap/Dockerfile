# Builds lintel_<version>_aarch64.eap for ARTPEC-8 cameras on AXIS OS 12.
#   docker build -f acap/Dockerfile -t lintel-acap .
#   docker cp $(docker create lintel-acap):/opt/app ./build
ARG SDK_VERSION=12.9.0

FROM golang:1-bookworm AS go
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.1.0
RUN CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" -o /out/lintel ./cmd/lintel

FROM axisecp/acap-native-sdk:${SDK_VERSION}-aarch64-ubuntu24.04
COPY acap/app /opt/app/
COPY LICENSE /opt/app/LICENSE
COPY --from=go /out/lintel /opt/app/lintel
WORKDIR /opt/app
RUN . /opt/axis/acapsdk/environment-setup* && acap-build ./
