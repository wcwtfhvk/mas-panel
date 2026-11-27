FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/mas-panel .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata \
    && mkdir -p /opt/mas-panel/data /opt/mas-panel/data/scripts /opt/mas-panel/data/certs /opt/mas-panel/data/logs
COPY --from=build /out/mas-panel /opt/mas-panel/mas-panel
WORKDIR /opt/mas-panel
EXPOSE 80 443 8081
ENV MAS_PANEL_DATA=/opt/mas-panel/data \
    MAS_PANEL_PORT=8081 \
    MAS_PANEL_HTTP_PORT=80 \
    MAS_PANEL_TLS_PORT=443 \
    MAS_PANEL_TLS_ENABLED=true \
    MAS_PANEL_CERT_MODE=auto \
    TZ=Asia/Shanghai
ENTRYPOINT ["/opt/mas-panel/mas-panel", "serve"]
