import { useEffect, useMemo, useRef } from "react";
import { hash } from "./StudioArt";
import type { StudioAgent } from "./studioAgents";

// Everyone in the Studio has a first name, so five workspaces don't hold five
// people called "Main". What they are (Main, a session, a schedule, a reviewer)
// stays next to it. Names are only used in the Studio.
const names = `Ada Alba Alma Amos Anouk Anton Arlo Asa Astrid Aya Bea Benno Bess Birk Bo Bram Briar Bruno Cleo Cato Celia Cosmo Cyra Dag Dara Dante Dilan Dora Ebba Edda Eli Elio Elke Ember Emil Enzo Esme Ezra
  Faye Felix Fenna Fern Finn Flora Freya Gaia Gus Greta Hana Hugo Hedda Hope Ida Idris Iggy Ilse Imani Ines Ingo Iris Isla Ivo Ivy Jace Jada Jonas Jools Joss Juno Kai Kaia Kasper Kira Kit Klaas Koa Lars Lena Leo Levi Lia Linus Lotte Lou Luca Luna Mabel Mads Maeve Mara Mats Maya Mika Mila Milo Mina Moss Nadia Nell Nico Nina Noor Nora Odin Olga Oona Orla Oskar Otis Otto Pax Penn Petra Pia Pim Pip Polly
  Quinn Rafa Ravi Remy Rhea Rico Rio Roos Rosa Ruby Rufus Rune Sage Sami Sanne Saskia Silas Sol Stella Suki Sven Tara Tess Theo Thea Tilda Timo Tove Uma Uri Vera Vida Vigo Wanda Wes Willa Wren Xeno Yara Yuki Yves Zane Zara Zeno Ziggy Zoe`.split(/\s+/);

const storageKey = "anvil.studio.names";
// How many people who left are remembered, so their name isn't given away.
const remembered = 80;

function readNames(): Record<string, string> {
  try {
    const saved = JSON.parse(window.localStorage.getItem(storageKey) || "{}") as Record<string, string>;
    return saved && typeof saved === "object" ? saved : {};
  } catch { return {}; }
}

// assignNames gives everyone without a name the one their key points at, or
// the next free one when someone has or had it. A name once given stays.
export function assignNames(keys: string[], saved: Record<string, string>): Record<string, string> {
  const present = new Set(keys);
  // Later entries are newer; whoever isn't here is forgotten oldest first.
  const absent = Object.keys(saved).filter((key) => !present.has(key)).slice(-remembered);
  const kept = new Set([...absent, ...keys]);
  const given = Object.fromEntries(Object.entries(saved).filter(([key]) => kept.has(key)));
  const taken = new Set(Object.values(given));
  for (const key of keys) {
    if (given[key]) continue;
    const start = hash(`name:${key}`) % names.length;
    let name = names[start];
    for (let i = 1; taken.has(name); i++) name = i < names.length ? names[(start + i) % names.length] : `${names[start]} ${i - names.length + 2}`;
    taken.add(name);
    given[key] = name;
  }
  return given;
}

// usePeopleNames names the agents. Names come from their keys, so other
// browsers show the same ones, unless two agents clash: then who came first
// differs. This browser remembers what it gave, so nobody is ever renamed.
export function usePeopleNames(agents: Pick<StudioAgent, "key">[]): Record<string, string> {
  const signature = agents.map((agent) => agent.key).join("\n");
  const people = useRef<Record<string, string>>({});
  const named = useMemo(() => {
    // What is stored wins, as another tab may have named someone.
    people.current = assignNames(signature ? signature.split("\n") : [], { ...people.current, ...readNames() });
    return people.current;
  }, [signature]);
  useEffect(() => {
    if (signature) try { window.localStorage.setItem(storageKey, JSON.stringify(named)); } catch { /* storage blocked: remembered until reload */ }
  }, [named]);
  return named;
}
