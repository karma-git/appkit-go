#!/bin/sh
set -eu
dest=${1:?Supply a new directory}
here=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
mkdir "$dest"
dest=$(cd "$dest" && pwd)
cd "$here/../../templates/expo"
cp -R app progress.mjs .nvmrc .gitignore NOTICE *.ts *.tsx *.json *.js *.css "$dest/"
cd "$here"
cp -R app entry.js *.ts *.tsx *.mjs openapi.json "$dest/"
(cd "$dest" && npm pkg set main=entry.js)
