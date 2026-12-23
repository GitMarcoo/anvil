import { useEffect, useMemo, useRef } from "react";
import { hash } from "./StudioArt";
import type { StudioAgent } from "./studioAgents";

// Everyone in the Studio is someone famous, from history or anime, so five
// workspaces don't hold five people called "Main". What they are (Main, a
// session, a schedule, a reviewer) stays next to it. Names are only used in
// the Studio.
const names = `Albert Einstein, Eren Yeager, Mikasa Ackerman, Marie Curie, Levi Ackerman, Isaac Newton, Armin Arlert, Hange Zoë,
  Ada Lovelace, Naruto Uzumaki, Alan Turing, Sasuke Uchiha, Sakura Haruno, Grace Hopper, Kakashi Hatake, Nikola Tesla,
  Itachi Uchiha, Jiraiya, Galileo Galilei, Rock Lee, Charles Darwin, Goku, Vegeta, Leonardo da Vinci, Gohan,
  Vincent van Gogh, Piccolo, Bulma, Rembrandt, Krillin, Frida Kahlo, Monkey D. Luffy, Roronoa Zoro, Pablo Picasso, Nami,
  Salvador Dalí, Usopp, Sanji, Johannes Vermeer, Tony Chopper, Claude Monet, Nico Robin, Franky, Bob Ross, Light Yagami,
  Mozart, L Lawliet, Ryuk, Beethoven, Edward Elric, Bach, Alphonse Elric, Roy Mustang, Chopin, Winry Rockbell,
  Elvis Presley, Tanjiro Kamado, Nezuko Kamado, Freddie Mercury, Zenitsu Agatsuma, David Bowie, Inosuke Hashibira,
  Gojo Satoru, Jimi Hendrix, Yuji Itadori, Louis Armstrong, Megumi Fushiguro, Nobara Kugisaki, Ella Fitzgerald,
  Nanami Kento, Cleopatra, Izuku Midoriya, All Might, Julius Caesar, Katsuki Bakugo, Napoleon, Shoto Todoroki,
  Ochaco Uraraka, Joan of Arc, Saitama, Socrates, Genos, Gon Freecss, Plato, Killua Zoldyck, Aristotle, Kurapika, Leorio,
  Archimedes, Hisoka, Pythagoras, Ichigo Kurosaki, Rukia Kuchiki, Hypatia, Kisuke Urahara, Confucius, Spike Spiegel,
  Faye Valentine, Spinoza, Jet Black, Descartes, Lelouch, C.C., Shakespeare, Shinji Ikari, Jane Austen, Rei Ayanami,
  Asuka Langley, Mark Twain, Sailor Moon, Oscar Wilde, Totoro, Chihiro, Agatha Christie, Howl, Edgar Allan Poe, Kiki,
  Ponyo, Jules Verne, Ash Ketchum, Mary Shelley, Pikachu, Misty, J.R.R. Tolkien, Brock, Charlie Chaplin, Jotaro Kujo,
  Joseph Joestar, Audrey Hepburn, Dio Brando, Bruce Lee, Frieren, Fern, Marilyn Monroe, Himmel, Houdini, Anya Forger,
  Loid Forger, Amelia Earhart, Yor Forger, Neil Armstrong, Bond Forger, Mob, Yuri Gagarin, Reigen Arataka, Marco Polo,
  Denji, Power, Carl Sagan, Makima, Stephen Hawking, Inuyasha, Kagome, Richard Feynman, Astro Boy, Rosalind Franklin,
  Doraemon, Vash the Stampede, Katherine Johnson, Senku Ishigami, Hedy Lamarr, Shoyo Hinata, Tobio Kageyama, Johan Cruijff,
  Violet Evergarden, Muhammad Ali, Holo, Pelé`.split(/,\s+/);

// Another key than the first names had, so everyone gets a new one once.
const storageKey = "anvil.studio.famous-names", oldStorageKey = "anvil.studio.names";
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
    if (signature) try { window.localStorage.setItem(storageKey, JSON.stringify(named)); window.localStorage.removeItem(oldStorageKey); } catch { /* storage blocked: remembered until reload */ }
  }, [named]);
  return named;
}
