# TLS termination

FaceSearch speaks plain HTTP. For any deployment beyond localhost put a
reverse proxy in front and set `FS_SECURE_COOKIES=true` on the api service
(this makes session cookies `Secure` and enables HSTS).

## Caddy (automatic HTTPS)

```caddy
facesearch.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

## nginx

```nginx
server {
    listen 443 ssl http2;
    server_name facesearch.example.com;
    # ssl_certificate / ssl_certificate_key: your certs
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        client_max_body_size 512m;   # must exceed the zip upload cap
    }
}
```

Note: with `FS_SECURE_COOKIES=true`, plain-HTTP access to the app will not
work (Secure cookies are rejected) — that is intended.
