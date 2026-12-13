FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir -p /out/data && CGO_ENABLED=0 go build -trimpath -o /out/stiletto ./cmd/stiletto

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/stiletto /usr/local/bin/stiletto
COPY --from=build --chown=65532:65532 /out/data /data
WORKDIR /data
ENV STILETTO_STATE=/data/state.sqlite
ENTRYPOINT ["/usr/local/bin/stiletto"]
CMD ["help"]
