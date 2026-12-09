# Builds any one plugin: docker build --build-arg PLUGIN=radarr -t marquee-plugin-radarr .
FROM golang:1.24 AS build
ARG PLUGIN
WORKDIR /src
COPY . .
RUN test -n "$PLUGIN" && test -d "./$PLUGIN" \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/plugin "./$PLUGIN"

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/plugin /plugin
ENV PLUGIN_LISTEN=:8099
EXPOSE 8099
ENTRYPOINT ["/plugin"]
