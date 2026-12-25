# A Linux host with systemd and sshd, for make integration.
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv openssh-server sudo curl && \
    rm -rf /var/lib/apt/lists/* && mkdir -p /run/sshd && \
    useradd -m -s /bin/bash deployer && echo 'deployer ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/deployer && \
    useradd -m -s /bin/bash nosudo && systemctl enable ssh
CMD ["/sbin/init"]
