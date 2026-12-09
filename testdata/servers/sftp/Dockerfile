FROM alpine:3.20
# SFTP only, no shell: mirrors hosting accounts without SSH access.
RUN apk add --no-cache openssh-server openssh-sftp-server \
 && ssh-keygen -A \
 && adduser -D -h /home/hoist hoist && echo 'hoist:hoistpw' | chpasswd \
 && mkdir -p /home/hoist/www /home/hoist/.ssh && chown -R hoist:hoist /home/hoist \
 && printf 'PasswordAuthentication yes\nKbdInteractiveAuthentication no\nSubsystem sftp internal-sftp\nMatch User hoist\n  ForceCommand internal-sftp\n  AllowTcpForwarding no\n' > /etc/ssh/sshd_config.d/hoist.conf \
 && sed -i 's/^Subsystem/#Subsystem/' /etc/ssh/sshd_config
CMD ["/usr/sbin/sshd", "-D", "-e"]
