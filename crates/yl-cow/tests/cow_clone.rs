use std::fs;
use std::path::PathBuf;
use yl_cow::{CowError, CowStore};

fn unique_test_dir(name: &str) -> PathBuf {
    let dir = std::env::temp_dir().join(format!("yuling-cow-test-{}-{name}", std::process::id()));
    let _ = fs::remove_dir_all(&dir);
    fs::create_dir_all(&dir).expect("create temp test dir");
    dir
}

#[test]
fn rejects_paths_escaping_store_root_or_with_traversal() {
    let root = unique_test_dir("traversal");
    let store = CowStore::new(&root);
    let template = root.join("template.ext4");

    let outside = root.parent().expect("temp parent").join("outside.ext4");
    assert!(matches!(
        store.clone_disk(&template, &outside),
        Err(CowError::InvalidPath { .. })
    ));

    let dotdot = root.join("sandboxes/../escape.ext4");
    assert!(matches!(
        store.clone_disk(&template, &dotdot),
        Err(CowError::InvalidPath { .. })
    ));

    let _ = fs::remove_dir_all(&root);
}

#[test]
fn refuses_to_overwrite_existing_destination_disk() {
    let root = unique_test_dir("exists");
    let store = CowStore::new(&root);
    let template = root.join("template.ext4");
    let existing = root.join("sandboxes/existing.ext4");
    fs::create_dir_all(existing.parent().expect("parent")).expect("create parent");
    fs::write(&template, b"template").expect("write template");
    fs::write(&existing, b"live-vm-disk").expect("write existing");

    assert!(matches!(
        store.clone_disk(&template, &existing),
        Err(CowError::AlreadyExists { .. })
    ));
    assert_eq!(
        fs::read(&existing).expect("read existing"),
        b"live-vm-disk",
        "existing disk bytes must remain untouched"
    );

    let _ = fs::remove_dir_all(&root);
}

#[cfg(not(target_os = "linux"))]
#[test]
fn reports_unsupported_platform_on_non_linux_hosts() {
    let root = unique_test_dir("nonlinux");
    let store = CowStore::new(&root);
    let template = root.join("template.ext4");
    let dst = root.join("sandboxes/new.ext4");

    assert!(matches!(
        store.clone_disk(&template, &dst),
        Err(CowError::UnsupportedPlatform)
    ));

    let _ = fs::remove_dir_all(&root);
}
