FROM node:24.11.1 AS build-deps

WORKDIR /app/web
COPY ./package.json .
COPY ./package-lock.json .
RUN npm ci


FROM build-deps AS build

WORKDIR /app/web
COPY . .

# explicitly choose .env.prod
COPY .env.prod .env
RUN if [ ! -s .version.txt ]; then \
      printf 'HEAD: local\ntags:\nbranch: local\nbuildDate: unknown\n' > .version.txt; \
    fi
ARG NEXT_PUBLIC_DEFAULT_RESOLVER=127.0.0.11:53
ARG NEXT_PUBLIC_ENABLE_ROUTE_QUERY=false
ARG NEXT_PUBLIC_GITHUB_LOGIN_URL=__CLOUDPING_KEEP_DOTENV__
ARG NEXT_PUBLIC_GOOGLE_LOGIN_URL=__CLOUDPING_KEEP_DOTENV__
ARG NEXT_PUBLIC_ENTRA_LOGIN_URL=__CLOUDPING_KEEP_DOTENV__
ARG NEXT_PUBLIC_IEDON_LOGIN_URL=__CLOUDPING_KEEP_DOTENV__
ARG NEXT_PUBLIC_KIOUBIT_LOGIN_URL=__CLOUDPING_KEEP_DOTENV__
ARG NEXT_PUBLIC_VISITOR_LOGIN_URL=__CLOUDPING_KEEP_DOTENV__
RUN sh scripts/build-with-login-overrides.sh

FROM docker.io/library/caddy:latest AS prod-caddy

COPY --from=build /app/web/out /usr/share/nginx/html
COPY --from=build /app/web/.version.txt /usr/share/nginx/html/version.txt


FROM docker.io/library/nginx:alpine AS prod-nginx

COPY --from=build /app/web/out /usr/share/nginx/html
COPY --from=build /app/web/.version.txt /usr/share/nginx/html/version.txt
