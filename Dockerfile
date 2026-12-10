# Builds any one extension: docker build --build-arg EXTENSION=radarr -t marquee-extension-radarr .
FROM golang:1.24 AS build
ARG EXTENSION
ARG PLUGIN
WORKDIR /src
COPY . .
# PLUGIN is the build argument from before the rename; read for one more release
RUN id="${EXTENSION:-$PLUGIN}" && test -n "$id" && test -d "./$id" \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/extension "./$id"

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/extension /extension
ENV EXTENSION_LISTEN=:8099
EXPOSE 8099
ENTRYPOINT ["/extension"]
