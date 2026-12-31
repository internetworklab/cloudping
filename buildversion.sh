#!/bin/bash

# Note: after this is updated,
# .github/workflows/build.yml should be updated as well

script_path=$(realpath $0)
script_dir=$(dirname $script_path)
cd $script_dir

git rev-parse HEAD | xargs echo HEAD: >.version.txt
git --no-pager tag --points-at HEAD | xargs echo tags: >>.version.txt
git rev-parse --abbrev-ref HEAD | xargs echo branch: >> .version.txt
date -u '+%Y-%m-%dT%H:%M:%SZ' | xargs echo buildDate: >> .version.txt

tee cmd/globalping/.version.txt web/.version.txt < .version.txt
