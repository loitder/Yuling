use std::env;
use std::path::PathBuf;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let manifest_dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR")?);
    let proto_root = manifest_dir.join("../../api/proto");
    let node_proto = proto_root.join("yuling/node/v1/node.proto");

    println!("cargo:rerun-if-changed={}", proto_root.display());
    println!("cargo:rerun-if-changed={}", node_proto.display());

    let fds = protox::compile([&node_proto], [&proto_root])?;
    tonic_prost_build::configure().compile_fds(fds)?;
    Ok(())
}
