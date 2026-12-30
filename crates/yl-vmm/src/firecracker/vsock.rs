//! Firecracker hybrid `vsock`: `CONNECT <port>\n` answered by `OK <host_port>\n`.

use std::io;
use std::path::Path;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::UnixStream;

/// Longest accepted `OK <host_port>` reply line.
const MAX_REPLY_LINE: usize = 32;

/// Connects to `guest_port` through the VM's host-side `vsock` socket at `uds`.
///
/// On success the stream is a transparent byte pipe to the guest listener.
pub(super) async fn connect(uds: &Path, guest_port: u32) -> io::Result<UnixStream> {
    let mut stream = UnixStream::connect(uds).await?;
    handshake(&mut stream, guest_port).await?;
    Ok(stream)
}

/// Fails with `ConnectionRefused` when Firecracker hangs up (nothing listens on `guest_port`
/// yet) and with `InvalidData` on a malformed reply.
async fn handshake<S>(stream: &mut S, guest_port: u32) -> io::Result<()>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    stream
        .write_all(format!("CONNECT {guest_port}\n").as_bytes())
        .await?;
    // Byte-at-a-time so no guest bytes after the reply line are swallowed by a buffer.
    let mut line = Vec::with_capacity(MAX_REPLY_LINE);
    loop {
        let byte = match stream.read_u8().await {
            Ok(byte) => byte,
            Err(err) if err.kind() == io::ErrorKind::UnexpectedEof => {
                return Err(io::Error::new(
                    io::ErrorKind::ConnectionRefused,
                    "closed before handshake reply (guest port not listening)",
                ));
            }
            Err(err) => return Err(err),
        };
        if byte == b'\n' {
            break;
        }
        if line.len() == MAX_REPLY_LINE {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "handshake reply too long",
            ));
        }
        line.push(byte);
    }
    if line.starts_with(b"OK ") {
        return Ok(());
    }
    Err(io::Error::new(
        io::ErrorKind::InvalidData,
        format!(
            "unexpected handshake reply {:?}",
            String::from_utf8_lossy(&line)
        ),
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::duplex;

    /// Runs `handshake` against a peer that sends `reply` then hangs up; returns leftover bytes.
    async fn handshake_against(reply: &'static [u8]) -> io::Result<Vec<u8>> {
        let (mut host, mut fc) = duplex(256);
        let peer = tokio::spawn(async move {
            let mut cmd = [0_u8; 13];
            fc.read_exact(&mut cmd).await.expect("read CONNECT");
            assert_eq!(&cmd, b"CONNECT 9000\n");
            fc.write_all(reply).await.expect("write reply");
        });
        let result = handshake(&mut host, 9000).await;
        peer.await.expect("peer task");
        result?;
        let mut rest = Vec::new();
        host.read_to_end(&mut rest).await?;
        Ok(rest)
    }

    #[tokio::test]
    async fn handshake_accepts_ok_and_classifies_failures() {
        let rest = handshake_against(b"OK 1073741824\nguest")
            .await
            .expect("OK reply");
        assert_eq!(
            rest, b"guest",
            "bytes after the reply line must not be consumed"
        );

        let refused = handshake_against(b"").await.expect_err("EOF");
        assert_eq!(refused.kind(), io::ErrorKind::ConnectionRefused);

        for bad in [&b"ERR refused\n"[..], &[b'O'; 64][..]] {
            let err = handshake_against(bad).await.expect_err("bad reply");
            assert_eq!(err.kind(), io::ErrorKind::InvalidData, "reply {bad:?}");
        }
    }
}
