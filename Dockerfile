FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/dom-max-bot ./cmd/maxbot

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/dom-max-bot /dom-max-bot
EXPOSE 8080
ENTRYPOINT ["/dom-max-bot"]
