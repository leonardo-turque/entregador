FROM golang:1.27-alpine AS montagem
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /saida/ ./cmd/...

FROM scratch
COPY --from=montagem /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=montagem /saida/ /
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/entregador"]
