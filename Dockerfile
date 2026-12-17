FROM --platform=$BUILDPLATFORM node:22-alpine AS web-build
WORKDIR /src/web
RUN npm install -g pnpm@12
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web-build /src/web/dist ./web/dist
ARG VERSION=dev
ARG GIT_SHA=unknown
ARG GIT_DATE=unknown
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags ui -trimpath \
      -ldflags "-s -w \
        -X github.com/Work-Fort/Combine/cmd.Version=${VERSION} \
        -X github.com/Work-Fort/Combine/cmd.CommitSHA=${GIT_SHA} \
        -X github.com/Work-Fort/Combine/cmd.CommitDate=${GIT_DATE}" \
      -o /combine ./cmd/combine

FROM alpine:3.21
RUN apk add --no-cache bash ca-certificates git git-lfs
COPY --from=build /combine /usr/local/bin/combine
VOLUME /combine-data
ENV COMBINE_DATA_PATH="/combine-data"
EXPOSE 23231/tcp 23232/tcp 23233/tcp
ENTRYPOINT ["combine"]
CMD ["serve"]
