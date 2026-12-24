use std::io::Cursor;
use yl_proto::{
    AgentErrorCode, CpuArch, FrameError, GuestEvent, GuestRequest, MAX_CONTROL_FRAME_BYTES,
    MAX_EVENT_FRAME_BYTES, OutputStream, SandboxId, read_frame, write_frame,
};

#[test]
fn sandbox_id_accepts_32_lowercase_hex_and_rejects_unsafe_inputs() {
    let valid = "0123456789abcdef0123456789abcdef";
    let id = SandboxId::try_new(valid).expect("valid 32-char lowercase hex must parse");
    assert_eq!(id.as_str(), valid);
    assert_eq!(id.to_string(), valid);

    for bad in [
        "",
        "short",
        "../0123456789abcdef0123456789ab",
        "0123456789ABCDEF0123456789abcdef",
        "0123456789abcdef0123456789abcdeg",
        "0123456789abcdef0123456789abcdef00",
    ] {
        let err = SandboxId::try_new(bad).expect_err("invalid sandbox id must fail");
        assert_eq!(err.invalid_input(), bad);
    }
}

#[test]
fn multi_frame_stream_round_trips_requests_and_events() {
    let mut wire = Vec::new();
    let requests = [
        GuestRequest::Ping,
        GuestRequest::ExecStart {
            exec_id: "exec-01".to_owned(),
            argv: vec![
                "python3".to_owned(),
                "-c".to_owned(),
                "print('hi\nthere')".to_owned(),
            ],
            cwd: "/workspace".to_owned(),
            env: vec![("LANG".to_owned(), "C.UTF-8".to_owned())],
        },
        GuestRequest::PostRestore {
            generation_id: "deadbeefcafebabe0123456789abcdef".to_owned(),
        },
    ];

    for req in &requests {
        write_frame(&mut wire, req, MAX_CONTROL_FRAME_BYTES).expect("encode request frame");
    }

    let mut cursor = Cursor::new(wire);
    for expected in &requests {
        let got: GuestRequest =
            read_frame(&mut cursor, MAX_CONTROL_FRAME_BYTES).expect("decode request frame");
        assert_eq!(&got, expected);
    }

    let err = read_frame::<_, GuestRequest>(&mut cursor, MAX_CONTROL_FRAME_BYTES)
        .expect_err("reading past stream end must return EOF");
    assert!(matches!(err, FrameError::UnexpectedEof));
}

#[test]
fn events_and_error_variants_preserve_binary_chunks() {
    let mut wire = Vec::new();
    let events = [
        GuestEvent::Pong {
            agent_version: "0.1.0".to_owned(),
            pid: 1,
        },
        GuestEvent::OutputChunk {
            stream: OutputStream::Stdout,
            data: vec![0x00, 0xff, b'\n', b'A'],
        },
        GuestEvent::Error {
            code: AgentErrorCode::Unimplemented,
            message: "scheduled for M1".to_owned(),
        },
        GuestEvent::ExecExit {
            exit_code: 0,
            stdout_truncated: false,
            stderr_truncated: false,
        },
    ];

    for ev in &events {
        write_frame(&mut wire, ev, MAX_EVENT_FRAME_BYTES).expect("encode event frame");
    }

    let mut cursor = Cursor::new(wire);
    for expected in &events {
        let got: GuestEvent =
            read_frame(&mut cursor, MAX_EVENT_FRAME_BYTES).expect("decode event frame");
        assert_eq!(&got, expected);
    }
}

#[test]
fn oversized_or_zero_length_frame_rejected_before_payload_read() {
    let mut tiny_buf = Vec::new();
    let req = GuestRequest::ExecStart {
        exec_id: "exec-big".to_owned(),
        argv: vec!["x".repeat(256)],
        cwd: "/workspace".to_owned(),
        env: Vec::new(),
    };
    let err = write_frame(&mut tiny_buf, &req, 64).expect_err("frame exceeding limit must fail");
    assert!(matches!(err, FrameError::FrameTooLarge { limit: 64, .. }));
    assert!(
        tiny_buf.is_empty(),
        "no partial header bytes may be written"
    );

    // Declared 64 MiB frame in 4-byte header must fail immediately without reading 64 MiB.
    let forged_header = (64_u32 * 1024 * 1024).to_be_bytes();
    let mut reader = Cursor::new(forged_header);
    let err = read_frame::<_, GuestRequest>(&mut reader, 1024)
        .expect_err("forged huge header must be rejected");
    assert!(matches!(err, FrameError::FrameTooLarge { limit: 1024, .. }));

    // Declared 0-byte frame is invalid.
    let zero_header = 0_u32.to_be_bytes();
    let mut zero_reader = Cursor::new(zero_header);
    let err = read_frame::<_, GuestRequest>(&mut zero_reader, 1024)
        .expect_err("zero-length header must be rejected");
    assert!(matches!(
        err,
        FrameError::FrameTooLarge {
            size: 0,
            limit: 1024
        }
    ));
}

#[test]
fn current_cpu_arch_is_detected() {
    let arch = CpuArch::current().expect("supported developer/CI CPU architecture");
    assert!(matches!(arch.as_str(), "aarch64" | "x86_64"));
}
