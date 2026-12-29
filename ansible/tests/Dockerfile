FROM python:3.12-slim
# Install real SSH and sudo tools for host_access fixtures. Debian's python3 is the
# remote Ansible interpreter; it differs from the image's /usr/local/bin/python.
#
# acl lets Ansible safely share temporary files when becoming a non-root app_user. gzip
# is needed for the database backup tests.
RUN apt-get update && apt-get install -y --no-install-recommends \
    tar gzip jq openssh-server openssh-client sudo python3 acl \
    && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /tmp/requirements.txt
RUN pip --no-cache-dir install -r /tmp/requirements.txt
WORKDIR /src
CMD ["python", "-m", "unittest", "discover", "-s", "/src/ansible/tests", "-p", "test_*.py", "-v"]
