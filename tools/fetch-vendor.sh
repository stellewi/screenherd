#!/bin/bash
# Fetch the third-party web assets vendored under server/web/static/vendor.
# Usage: tools/fetch-vendor.sh <output-dir>
set -e
OUT=${1:?output dir}; TMP=$(mktemp -d); mkdir -p "$OUT"
get(){ # name -> prints version, extracts to $TMP/name
  local meta; meta=$(curl -fsSL "https://registry.npmjs.org/$1/latest")
  local ver tar sum; ver=$(echo "$meta" | jq -r .version); tar=$(echo "$meta" | jq -r .dist.tarball); sum=$(echo "$meta" | jq -r .dist.shasum)
  curl -fsSL -o "$TMP/$1.tgz" "$tar"; echo "$sum  $TMP/$1.tgz" | sha1sum -c - >/dev/null
  mkdir -p "$TMP/$1"; tar -xzf "$TMP/$1.tgz" -C "$TMP/$1"; echo "$1 $ver ($(echo "$meta" | jq -r .license))"
}
get admin-lte; get bootstrap; get bootstrap-icons
mkdir -p "$OUT/adminlte" "$OUT/bootstrap" "$OUT/bootstrap-icons/fonts"
cp "$TMP/admin-lte/package/dist/css/adminlte.min.css" "$TMP/admin-lte/package/dist/js/adminlte.min.js" "$TMP/admin-lte/package/LICENSE" "$OUT/adminlte/"
cp "$TMP/bootstrap/package/dist/js/bootstrap.bundle.min.js" "$TMP/bootstrap/package/LICENSE" "$OUT/bootstrap/"
cp "$TMP/bootstrap-icons/package/font/bootstrap-icons.min.css" "$TMP/bootstrap-icons/package/LICENSE" "$OUT/bootstrap-icons/"
cp "$TMP/bootstrap-icons/package/font/fonts/bootstrap-icons.woff2" "$OUT/bootstrap-icons/fonts/"
rm -rf "$TMP"; find "$OUT" -type f -printf "%s %P\n"
