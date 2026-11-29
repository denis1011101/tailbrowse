FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web/ web/
RUN CGO_ENABLED=1 go build -trimpath -o /out/tailbrowse .

FROM debian:trixie-slim AS portal
RUN apt-get update && apt-get install -y --no-install-recommends novnc \
  && rm -rf /var/lib/apt/lists/* \
  && useradd --uid 10001 --no-create-home app \
  && install -d -o 10001 -g 10001 /app-data
COPY --from=build /out/tailbrowse /usr/local/bin/
COPY profiles.json /etc/tailbrowse/profiles.json
ENV TAILBROWSE_LISTEN=0.0.0.0:8080 \
    TAILBROWSE_DB=/app-data/tailbrowse.sqlite3 \
    TAILBROWSE_PROFILES=/etc/tailbrowse/profiles.json
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/tailbrowse"]

FROM debian:trixie-slim AS browser
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates chromium fonts-dejavu-core openbox websockify x11-utils x11vnc xvfb \
  && rm -rf /var/lib/apt/lists/* \
  && useradd --uid 10001 --no-create-home --home-dir /browser browser \
  && install -d -o 10001 -g 10001 /browser /socket
COPY --from=build /out/tailbrowse /usr/local/bin/
COPY --chmod=755 deploy/start-browser.sh /usr/local/bin/
COPY deploy/chromium-network.json /etc/chromium/policies/managed/tailbrowse-network.json
ENV HOME=/browser DISPLAY=:0
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/start-browser.sh"]
