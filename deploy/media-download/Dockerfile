# 先在 backend 目录交叉编译出 media-download，再在本目录 railway up，见 README。
FROM gcr.io/distroless/static-debian12:nonroot
COPY --chmod=755 media-download /media-download
ENTRYPOINT ["/media-download"]
