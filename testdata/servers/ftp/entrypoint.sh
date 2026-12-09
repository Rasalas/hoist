#!/bin/sh
# FTP_TLS=1: TLS mandatory for control and data. Otherwise AUTH TLS is refused.
set -e
tls=""
if [ "$FTP_TLS" = "1" ]; then tls="-Y 3"; fi
exec pure-ftpd -l unix -E -A -H -R \
  -S "0.0.0.0,${FTP_PORT:-21}" -p "${PASV_MIN}:${PASV_MAX}" -P 127.0.0.1 \
  $tls
