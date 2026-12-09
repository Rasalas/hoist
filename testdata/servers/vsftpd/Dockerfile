FROM debian:bookworm-slim
# vsftpd from Debian, chrooted users, explicit TLS required. It runs under xinetd:
# in standalone mode the listener segfaults on the second TLS session (Debian
# 3.0.3 here, 3.0.5 on Alpine), so every connection gets a fresh process.
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends vsftpd xinetd openssl procps \
 && rm -rf /var/lib/apt/lists/* \
 && useradd -m -d /home/hoist -s /bin/sh hoist && echo 'hoist:hoistpw' | chpasswd \
 && mkdir -p /home/hoist/www && chown hoist:hoist /home/hoist/www \
 && mkdir -p /etc/ssl/private /var/run/vsftpd/empty \
 && openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=localhost" \
    -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" \
    -keyout /etc/ssl/private/key.pem -out /etc/ssl/private/cert.pem \
 && chmod 600 /etc/ssl/private/key.pem
COPY vsftpd.conf /etc/vsftpd.conf
COPY xinetd.conf /etc/xinetd.d/vsftpd
CMD ["xinetd", "-dontfork"]
