FROM alpine:3.20
# SSH with a shell: release targets and tasks. Port 2222 (../sftp) stays SFTP-only.
RUN apk add --no-cache openssh-server openssh-sftp-server coreutils tar gzip rsync \
 && ssh-keygen -A \
 && adduser -D -s /bin/sh -h /home/hoist hoist && echo 'hoist:hoistpw' | chpasswd \
 && mkdir -p /home/hoist/www /home/hoist/.ssh && chmod 700 /home/hoist/.ssh && chown -R hoist:hoist /home/hoist \
 && printf 'PasswordAuthentication yes\nKbdInteractiveAuthentication no\nSubsystem sftp internal-sftp\nAllowTcpForwarding yes\n' > /etc/ssh/sshd_config.d/hoist.conf \
 && sed -i 's/^Subsystem/#Subsystem/' /etc/ssh/sshd_config
COPY php composer /usr/local/bin/
RUN chmod 755 /usr/local/bin/php /usr/local/bin/composer
CMD ["/usr/sbin/sshd", "-D", "-e"]
