FROM debian:bookworm-slim
# ProFTPD as on most German shared hosts: chrooted users, explicit TLS required.
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends proftpd-core proftpd-mod-crypto openssl procps \
 && rm -rf /var/lib/apt/lists/* \
 && useradd -m -d /home/hoist -s /bin/sh hoist && echo 'hoist:hoistpw' | chpasswd \
 && mkdir -p /home/hoist/www && chown hoist:hoist /home/hoist/www \
 && mkdir -p /etc/ssl/private \
 && openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=localhost" \
    -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" \
    -keyout /etc/ssl/private/key.pem -out /etc/ssl/private/cert.pem \
 && chmod 600 /etc/ssl/private/key.pem
COPY proftpd.conf /etc/proftpd/proftpd.conf
CMD ["proftpd", "--nodaemon", "-c", "/etc/proftpd/proftpd.conf"]
