import { hash } from "./StudioArt";
import type { StudioAgent } from "./studioAgents";

// Everyone in the Studio has a first name, so five workspaces don't hold five
// people called "Main". What they are (Main, a session, a schedule, a reviewer)
// stays next to it. Names are only used in the Studio.
const names = `Ada Alba Alma Amos Anouk Anton Arlo Asa Astrid Aya Bea Benno Bess Birk Bo Bram Briar Bruno Cleo Cato Celia Cosmo Cyra Dag Dara Dante Dilan Dora Ebba Edda Eli Elio Elke Ember Emil Enzo Esme Ezra
  Faye Felix Fenna Fern Finn Flora Freya Gaia Gus Greta Hana Hugo Hedda Hope Ida Idris Iggy Ilse Imani Ines Ingo Iris Isla Ivo Ivy Jace Jada Jonas Jools Joss Juno Kai Kaia Kasper Kira Kit Klaas Koa Lars Lena Leo Levi Lia Linus Lotte Lou Luca Luna Mabel Mads Maeve Mara Mats Maya Mika Mila Milo Mina Moss Nadia Nell Nico Nina Noor Nora Odin Olga Oona Orla Oskar Otis Otto Pax Penn Petra Pia Pim Pip Polly
  Quinn Rafa Ravi Remy Rhea Rico Rio Roos Rosa Ruby Rufus Rune Sage Sami Sanne Saskia Silas Sol Stella Suki Sven Tara Tess Theo Thea Tilda Timo Tove Uma Uri Vera Vida Vigo Wanda Wes Willa Wren Xeno Yara Yuki Yves Zane Zara Zeno Ziggy Zoe`.split(/\s+/);

// peopleNames gives every agent a name that comes from its key, so it is the
// same after a reload and in another browser. When two would share one, the
// agent listed first keeps it and the other takes the next free name: list
// agents that came first, first.
export function peopleNames(agents: Pick<StudioAgent, "key">[]): Record<string, string> {
  const given: Record<string, string> = {}, taken = new Set<string>();
  for (const { key } of agents) {
    const start = hash(`name:${key}`) % names.length;
    let name = names[start];
    for (let i = 1; taken.has(name); i++) name = i < names.length ? names[(start + i) % names.length] : `${names[start]} ${i}`;
    taken.add(name);
    given[key] = name;
  }
  return given;
}
