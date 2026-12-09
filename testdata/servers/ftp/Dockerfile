FROM alpine:3.20
RUN apk add --no-cache pure-ftpd openssl \
 && adduser -D -h /home/hoist hoist && echo 'hoist:hoistpw' | chpasswd \
 && mkdir -p /home/hoist/www && chown hoist:hoist /home/hoist/www \
 && mkdir -p /etc/ssl/private \
 && openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=localhost" \
    -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" \
    -keyout /tmp/key.pem -out /etc/ssl/private/cert.pem \
 && cat /tmp/key.pem /etc/ssl/private/cert.pem > /etc/ssl/private/pure-ftpd.pem \
 && chmod 600 /etc/ssl/private/pure-ftpd.pem && rm /tmp/key.pem
COPY entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh
CMD ["/entrypoint.sh"]
