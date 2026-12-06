"use strict"

const assert = require("node:assert/strict")
const test = require("node:test")
const fixtures = require("./fixtures/abi-v1.json")
const { channel_step } = require("./plugin.js")

function step(input) {
  let output
  globalThis.Host = {
    inputString: () => JSON.stringify(input),
    outputString: (text) => { output = JSON.parse(text) },
  }
  try {
    channel_step()
    return output
  } finally {
    delete globalThis.Host
  }
}

for (const { name, input, output } of fixtures) {
  test(name, () => assert.deepEqual(step(input), output))
}

test("reject an unsupported ABI major", () => {
  assert.throws(() => step({ ...fixtures[0].input, v: 2 }), /ABI v1/)
})

test("reject an unsupported operation before using its response", () => {
  const input = { ...fixtures[1].input, op: "unrecognized" }
  assert.throws(() => step(input), /Unsupported channel operation/)
})
