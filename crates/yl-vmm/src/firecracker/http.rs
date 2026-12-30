//! One-shot HTTP/1.1 request/response over a Unix domain socket.
//!
//! Pure wire layer: knows nothing about Firecracker. Non-2xx statuses are returned as `Ok`;
//! malformed or oversized responses fail with [`io::ErrorKind::InvalidData`].

use std::io;
use std::path::Path;
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::net::UnixStream;

/// Upper bound on a whole response (head and body); Firecracker replies are tiny.
const MAX_RESPONSE_BYTES: u64 = 64 * 1024;

/// Status code and body of one HTTP response.
#[derive(Debug)]
pub(super) struct Response {
    pub status: u16,
    pub body: Vec<u8>,
}

/// Sends `method path` with an optional JSON `body` and reads exactly one response.
pub(super) async fn send(
    sock: &Path,
    method: &str,
    path: &str,
    body: Option<&[u8]>,
) -> io::Result<Response> {
    let mut stream = UnixStream::connect(sock).await?;
    let mut request = format!("{method} {path} HTTP/1.1\r\nHost: localhost\r\n");
    if let Some(body) = body {
        request.push_str("Content-Type: application/json\r\n");
        request.push_str(&format!("Content-Length: {}\r\n", body.len()));
    }
    request.push_str("\r\n");
    stream.write_all(request.as_bytes()).await?;
    if let Some(body) = body {
        stream.write_all(body).await?;
    }

    let mut reader = BufReader::new(stream.take(MAX_RESPONSE_BYTES));
    let mut line = String::new();
    read_line(&mut reader, &mut line).await?;
    let status = line
        .split_whitespace()
        .nth(1)
        .filter(|_| line.starts_with("HTTP/1."))
        .and_then(|code| code.parse().ok())
        .ok_or_else(|| invalid(format!("bad status line {line:?}")))?;

    let mut content_length = 0_u64;
    loop {
        read_line(&mut reader, &mut line).await?;
        if line == "\r\n" {
            break;
        }
        if let Some((name, value)) = line.split_once(':')
            && name.eq_ignore_ascii_case("content-length")
        {
            content_length = value
                .trim()
                .parse()
                .map_err(|_| invalid(format!("bad content-length {value:?}")))?;
        }
    }
    if content_length > MAX_RESPONSE_BYTES {
        return Err(invalid(format!(
            "content-length {content_length} exceeds {MAX_RESPONSE_BYTES}"
        )));
    }

    let mut body = Vec::new();
    reader.take(content_length).read_to_end(&mut body).await?;
    if body.len() as u64 != content_length {
        return Err(invalid("truncated response body".to_owned()));
    }
    Ok(Response { status, body })
}

/// Replaces `line` with the next CRLF-terminated line; EOF mid-head is an error.
async fn read_line<R: AsyncBufReadExt + Unpin>(
    reader: &mut R,
    line: &mut String,
) -> io::Result<()> {
    line.clear();
    if reader.read_line(line).await? == 0 || !line.ends_with('\n') {
        return Err(invalid("unexpected end of response head".to_owned()));
    }
    Ok(())
}

fn invalid(msg: String) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, msg)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::net::UnixListener;

    /// Answers one `send` with `reply`, written in `chunk`-sized pieces, and returns the result.
    async fn roundtrip(reply: &'static [u8], chunk: usize) -> io::Result<Response> {
        static SEQ: AtomicUsize = AtomicUsize::new(0);
        let dir = std::env::temp_dir().join(format!(
            "yl-vmm-http-{}-{}",
            std::process::id(),
            SEQ.fetch_add(1, Ordering::Relaxed)
        ));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).expect("create test dir");
        let sock = dir.join("api.sock");
        let listener = UnixListener::bind(&sock).expect("bind test socket");
        let server = tokio::spawn(async move {
            let (mut conn, _) = listener.accept().await.expect("accept");
            let mut head = [0_u8; 1024];
            let _ = conn.read(&mut head).await;
            for piece in reply.chunks(chunk) {
                let _ = conn.write_all(piece).await;
            }
        });
        let resp = send(&sock, "PUT", "/actions", Some(br#"{"a":1}"#)).await;
        server.await.expect("server task");
        let _ = std::fs::remove_dir_all(&dir);
        resp
    }

    #[tokio::test]
    async fn parses_success_error_and_rejects_malformed_responses() {
        let ok = roundtrip(b"HTTP/1.1 204 No Content\r\n\r\n", 7)
            .await
            .expect("204");
        assert_eq!((ok.status, ok.body.len()), (204, 0));

        let fault = roundtrip(
            b"HTTP/1.1 400 Bad Request\r\nContent-Length: 21\r\n\r\n{\"fault_message\":\"x\"}",
            3,
        )
        .await
        .expect("400 is a valid response");
        assert_eq!(fault.status, 400);
        assert_eq!(fault.body, b"{\"fault_message\":\"x\"}");

        for bad in [
            &b"garbage\r\n\r\n"[..],
            b"HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nshort",
            b"HTTP/1.1 200 OK\r\nContent-Length: 999999\r\n\r\n",
            b"HTTP/1.1 200 OK\r\n",
        ] {
            let err = roundtrip(bad, 4).await.expect_err("malformed must fail");
            assert_eq!(err.kind(), io::ErrorKind::InvalidData, "reply {bad:?}");
        }
    }
}
