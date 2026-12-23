# The Dockerfile of a release: puts the ready-made program into a small image.
# To build from source, use the Dockerfile in the repository instead.
FROM alpine:3.25
ARG TARGETARCH
RUN adduser -S -D -H -u 10001 -G nogroup trunkline && install -d -o trunkline -m 0750 /data
COPY LICENSE THIRD-PARTY-LICENSES.txt /licenses/
COPY --chmod=0755 bin/trunkline-linux-${TARGETARCH} /usr/local/bin/trunkline
USER trunkline
VOLUME /data
EXPOSE 8443
ENTRYPOINT ["trunkline"]
CMD ["server", "-http", ":8443", "-self-signed", "-db", "/data/trunkline.db"]
