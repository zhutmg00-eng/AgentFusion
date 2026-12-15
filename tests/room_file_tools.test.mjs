import { TEST_DATA_ROOT, onCleanup } from "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { RoomManager } from "../src/rooms/manager.js";
import { createRoomTools } from "../src/rooms/tools.js";
import { buildBot } from "../src/engine/archetypes.js";

async function makeRoom(name) {
  const store = new Store(path.join(TEST_DATA_ROOT, "data", `${name}.db`));
  const events = new EventBus(store);
  const manager = new RoomManager({
    store,
    events,
    engine: null,
    hooks: null,
    skills: null,
    archetypes: { buildBot },
  });
  onCleanup(() => {
    manager.dispose();
    store.close();
  });
  const created = await manager.create({
    title: "room file tools",
    members: ["boss", "coder", "writer", "analyst", "reviewer", "explore", "librarian"],
    include_roles: true,
  });
  return manager.get(created.room_id);
}

function roomToolNames(room, botId) {
  return room.runnerFor(botId).customTools.map((tool) => tool.name);
}

const FILE_SPACE = { list: () => [], save: async () => ({}), move: async () => ({}) };

function storedToolNames({ bots, botId, permissions = {}, throwBotRecord = false }) {
  const room = {
    room_id: "stored-room-tools",
    owner_id: "boss",
    members: Object.keys(bots),
    botArchetype: (id) => bots[id]?.archetype || id,
    botRecord: (id) => {
      if (throwBotRecord) throw new Error("bot store unavailable");
      return bots[id] || null;
    },
    isOwner: (id) => id === "boss",
    permissionsOf: (id) => permissions[id] || {},
    listMembers: () => [],
  };
  return createRoomTools({
    room,
    botId,
    permissions: permissions[botId] || {},
    fileSpace: FILE_SPACE,
  }).map((tool) => tool.name);
}

test("archetypes that declare room_file_save can actually save room files", async () => {
  const room = await makeRoom("room-file-save-by-archetype");

  for (const botId of ["coder", "writer", "analyst", "librarian"]) {
    const names = roomToolNames(room, botId);
    assert.ok(names.includes("room_file_save"), `${botId} must be able to save room files`);
  }

  const coderSave = room.runnerFor("coder").customTools.find((tool) => tool.name === "room_file_save");
  const saved = await coderSave.execute("save-coder", { name: "reports/coder.md", content: "hello from coder" });
  assert.match(saved.content[0].text, /file_id=/);
  assert.equal(room.fileSpace.read({ fileId: saved.details.file_id }).content, "hello from coder");

  // Read-only archetypes stay read-only.
  for (const botId of ["reviewer", "explore"]) {
    assert.equal(roomToolNames(room, botId).includes("room_file_save"), false, `${botId} must not save room files`);
  }

  // The declared surface stays narrow: only the librarian may move/rename files.
  assert.ok(roomToolNames(room, "librarian").includes("room_file_move"));
  for (const botId of ["coder", "writer", "analyst", "reviewer", "explore"]) {
    assert.equal(roomToolNames(room, botId).includes("room_file_move"), false, `${botId} must not move room files`);
  }
});

test("stored bots without room_tools keep the archetype save surface", () => {
  const names = storedToolNames({
    bots: { coder: { id: "coder", archetype: "coder" } },
    botId: "coder",
  });
  assert.ok(names.includes("room_file_save"), "legacy coder rows (no room_tools) must still save");
  assert.equal(names.includes("room_file_move"), false, "legacy coder rows still cannot move room files");
});

test("a stored room_tools declaration decides save access, but never grants move", () => {
  const bots = {
    coder: {
      id: "coder",
      archetype: "coder",
      room_tools: ["room_list_members", "room_file_list", "room_file_read"],
    },
    reviewer: {
      id: "reviewer",
      archetype: "reviewer",
      room_tools: ["room_list_members", "room_file_list", "room_file_read", "room_file_save", "room_file_move"],
    },
  };
  const coder = storedToolNames({ bots, botId: "coder" });
  assert.equal(coder.includes("room_file_save"), false, "stored coder surface without save must win");
  const reviewer = storedToolNames({ bots, botId: "reviewer" });
  assert.ok(reviewer.includes("room_file_save"), "stored reviewer surface with save must be honoured");
  assert.equal(reviewer.includes("room_file_move"), false, "persisted room_tools must not grant move");
});

test("a failed botRecord falls back to the archetype surface", () => {
  const names = storedToolNames({
    bots: { coder: { id: "coder", archetype: "coder" } },
    botId: "coder",
    throwBotRecord: true,
  });
  assert.ok(names.includes("room_file_save"), "archetype fallback must keep coder's save tool");
  assert.equal(names.includes("room_file_move"), false, "archetype fallback must not grant move");
});

test("can_write_files still grants save to a member without a stored declaration", () => {
  const names = storedToolNames({
    bots: { helper: { id: "helper", archetype: "reviewer" } },
    botId: "helper",
    permissions: { helper: { can_write_files: true } },
  });
  assert.ok(names.includes("room_file_save"), "can_write_files must still grant room_file_save");
});
