(module
  (func (export "channel_step") (result i32)
    (loop $forever (br $forever))
    (i32.const 0)))
