(module
  (import "wasi_snapshot_preview1" "fd_prestat_get" (func $prestat (param i32 i32) (result i32)))
  (import "extism:host/env" "alloc" (func $alloc (param i64) (result i64)))
  (import "extism:host/env" "store_u8" (func $store (param i64 i32)))
  (import "extism:host/env" "output_set" (func $output (param i64 i64)))
  (memory 1)
  (data (i32.const 0) "{\22v\22:1,\22id\22:\22sample-1\22,\22kind\22:\22login\22,\22data\22:{\22state\22:\22scanned\22}}")
  (func (export "channel_step") (result i32)
    (local $data i64)
    (local $index i32)
    ;; A host filesystem mount would preopen fd 3. Abort if one was supplied.
    (if (i32.eqz (call $prestat (i32.const 3) (i32.const 1024))) (then (return (i32.const 1))))
    (local.set $data (call $alloc (i64.const 65)))
    (loop $copy
      (call $store
        (i64.add (local.get $data) (i64.extend_i32_u (local.get $index)))
        (i32.load8_u (local.get $index)))
      (local.set $index (i32.add (local.get $index) (i32.const 1)))
      (br_if $copy (i32.lt_u (local.get $index) (i32.const 65))))
    (call $output (local.get $data) (i64.const 65))
    (i32.const 0)))
