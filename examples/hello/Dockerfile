# Built by the e2e test from this repository (hack/e2e.sh): a build argument,
# a build secret and a RUN step, served by an unprivileged nginx.
FROM nginxinc/nginx-unprivileged:1.29-alpine
ARG GREETING=hello
COPY index.html /usr/share/nginx/html/index.html
USER root
RUN --mount=type=secret,id=greeting_suffix,required=true \
    sed -i "s/__GREETING__/${GREETING} $(cat /run/secrets/greeting_suffix)/" /usr/share/nginx/html/index.html
USER 101
