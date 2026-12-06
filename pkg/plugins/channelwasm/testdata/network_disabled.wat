(module
  (import "extism:host/env" "alloc" (func $alloc (param i64) (result i64)))
  (import "extism:host/env" "store_u8" (func $store (param i64 i32)))
  (import "extism:host/env" "http_request" (func $http (param i64 i64) (result i64)))
  (memory 1)
  (data (i32.const 0) "{\22url\22:\22http://127.0.0.1:00000/\22,\22method\22:\22GET\22}")
  (func (export "channel_step") (result i32)
    (local $data i64)
    (local $index i32)
    (local.set $data (call $alloc (i64.const 48)))
    (loop $copy
      (call $store
        (i64.add (local.get $data) (i64.extend_i32_u (local.get $index)))
        (i32.load8_u (local.get $index)))
      (local.set $index (i32.add (local.get $index) (i32.const 1)))
      (br_if $copy (i32.lt_u (local.get $index) (i32.const 48))))
    (drop (call $http (local.get $data) (i64.const 0)))
    (i32.const 0)))
