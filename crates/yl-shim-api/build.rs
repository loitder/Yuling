use std::env;
use std::fs;
use std::path::{Path, PathBuf};
use ttrpc_codegen::{Codegen, Customize, ProtobufCustomize};

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let manifest_dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR")?);
    let proto_root = manifest_dir.join("../../api/proto");
    let shim_proto = proto_root.join("yuling/shim/v1/shim_ext.proto");
    let out_dir = PathBuf::from(env::var("OUT_DIR")?);

    println!("cargo:rerun-if-changed={}", proto_root.display());
    println!("cargo:rerun-if-changed={}", shim_proto.display());

    Codegen::new()
        .out_dir(&out_dir)
        .input(&shim_proto)
        .include(&proto_root)
        .rust_protobuf()
        .customize(Customize {
            async_all: true,
            gen_mod: false,
            ..Default::default()
        })
        .rust_protobuf_customize(ProtobufCustomize::default().gen_mod_rs(false))
        .run()?;

    // Strip file-level inner attributes (`#![...]`) so generated modules can be
    // cleanly included inside `pub mod v1` without tripping rustc or rustfmt.
    strip_inner_attrs(&out_dir.join("shim_ext.rs"))?;
    strip_inner_attrs(&out_dir.join("shim_ext_ttrpc.rs"))?;

    Ok(())
}

fn strip_inner_attrs(path: &Path) -> Result<(), Box<dyn std::error::Error>> {
    let content = fs::read_to_string(path)?;
    let filtered: String = content
        .lines()
        .filter(|line| {
            let trimmed = line.trim_start();
            !trimmed.starts_with("#![") && !trimmed.starts_with("//!")
        })
        .map(|line| format!("{line}\n"))
        .collect();
    fs::write(path, filtered)?;
    Ok(())
}
