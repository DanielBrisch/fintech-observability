FROM golang:1.27-alpine AS build
WORKDIR /app
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /simulator .

FROM scratch
COPY --from=build /simulator /simulator
ENTRYPOINT ["/simulator"]
