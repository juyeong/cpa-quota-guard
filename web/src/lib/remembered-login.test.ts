import assert from "node:assert/strict"
import { test } from "node:test"
import { readRememberedLogin, rememberedLoginStorageKey } from "./remembered-login.ts"

const page = new URL("https://cpa.example:8317/v0/resource/plugins/quota-guard/overview")
const state = { apiBase: page.origin, rememberPassword: true, managementKey: "fixture-management-key" }

function fixture(value: unknown, host = page.host) {
  const mask = Buffer.from(`cli-proxy-api-webui::secure-storage|${host}`)
  const bytes = Buffer.from(JSON.stringify(value))
  const encoded = Buffer.from(bytes.map((byte, i) => byte ^ mask[i % mask.length]!)).toString("base64")
  return `enc::v2::${encoded}`
}

function read(raw: string | null, url = page) {
  return readRememberedLogin({ getItem: (key) => {
    assert.equal(key, rememberedLoginStorageKey)
    return raw
  } }, url)
}

test("uses only the opted-in remembered key for the current CPA origin", () => {
  assert.equal(read(fixture({ state, version: 0 })), state.managementKey)
  assert.equal(read(fixture({ state: { ...state, apiBase: `${page.origin}/` } })), state.managementKey)
  assert.equal(read(fixture({ state: { ...state, managementKey: "demo passphrase café" } })), "demo passphrase café")
  for (const apiBase of ["http://cpa.example:8317", "https://cpa.example", "https://other.example:8317", "", "/", `blob:${page.origin}/fixture`]) {
    assert.equal(read(fixture({ state: { ...state, apiBase } })), "")
  }
  assert.equal(read(fixture({ state: { ...state, rememberPassword: false } })), "")
  assert.equal(read(fixture({ state: { ...state, rememberPassword: "true" } })), "")
  assert.equal(read(fixture({ state }, "other.example:8317")), "")
})

test("falls back for denied storage, legacy encodings, and missing or non-string keys", () => {
  for (const raw of [null, JSON.stringify({ state }), fixture({ state }).replace("v2", "v1"), "enc::v2::not base64!", fixture({}), fixture({ state: { ...state, managementKey: "  " } }), fixture({ state: { ...state, managementKey: 123 } })]) {
    assert.equal(read(raw), "")
  }
  assert.equal(readRememberedLogin({ getItem: () => { throw new Error("blocked") } }, page), "")
  assert.equal(read(fixture({ state }), new URL("file:///tmp/overview")), "")
})
