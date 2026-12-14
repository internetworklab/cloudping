#!/bin/sh
set -eu

# Docker build args use this sentinel to distinguish "not overridden" from an
# explicitly empty value, which hides a login button in web/app/login/page.tsx.
keep_dotenv=__CLOUDPING_KEEP_DOTENV__
override_file=.env.production.local
: > "$override_file"

put_override() {
  if [ "$2" != "$keep_dotenv" ]; then
    printf '%s=%s\n' "$1" "$2" >> "$override_file"
  fi
}

put_override NEXT_PUBLIC_GITHUB_LOGIN_URL "${NEXT_PUBLIC_GITHUB_LOGIN_URL-$keep_dotenv}"
put_override NEXT_PUBLIC_GOOGLE_LOGIN_URL "${NEXT_PUBLIC_GOOGLE_LOGIN_URL-$keep_dotenv}"
put_override NEXT_PUBLIC_ENTRA_LOGIN_URL "${NEXT_PUBLIC_ENTRA_LOGIN_URL-$keep_dotenv}"
put_override NEXT_PUBLIC_IEDON_LOGIN_URL "${NEXT_PUBLIC_IEDON_LOGIN_URL-$keep_dotenv}"
put_override NEXT_PUBLIC_KIOUBIT_LOGIN_URL "${NEXT_PUBLIC_KIOUBIT_LOGIN_URL-$keep_dotenv}"
put_override NEXT_PUBLIC_VISITOR_LOGIN_URL "${NEXT_PUBLIC_VISITOR_LOGIN_URL-$keep_dotenv}"

# Real environment variables take precedence over dotenv files. Unset the ARG
# values so Next.js consumes the production override file (or the original .env).
unset \
  NEXT_PUBLIC_GITHUB_LOGIN_URL \
  NEXT_PUBLIC_GOOGLE_LOGIN_URL \
  NEXT_PUBLIC_ENTRA_LOGIN_URL \
  NEXT_PUBLIC_IEDON_LOGIN_URL \
  NEXT_PUBLIC_KIOUBIT_LOGIN_URL \
  NEXT_PUBLIC_VISITOR_LOGIN_URL

exec npm run build
