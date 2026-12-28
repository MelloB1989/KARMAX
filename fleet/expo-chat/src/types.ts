import type { StyleProp, ViewStyle } from 'react-native';

/*
 * The contract of the chat. iOS (Swift), Android (Kotlin) and the web version draw the
 * same picture from the same values. Whoever uses it brings theme, words and figure;
 * nothing here knows an app, a server or a person.
 */

// ---------------------------------------------------------------------------- text

export type TextSpan = {
  text: string;
  bold?: boolean;
  italic?: boolean;
  code?: boolean;
  strike?: boolean;
  /** A tap sends it to `onLink`. */
  href?: string;
};

/** A link that is alive: a title with its own small figure. */
export type ChipSpan = {
  chip: { title: string; /** 0..1, the phase of the moon */ progress?: number; tone?: Tone };
  href: string;
};

export type Span = TextSpan | ChipSpan;

/** `waiting` is amber, `broken` is red: the rim of the figure, never its light. */
export type Tone = 'plain' | 'waiting' | 'broken';

export type ListEntry = {
  spans: Span[];
  /** 0 is the outermost list. */
  depth: number;
  /** The number or sign to draw: "1.", "2.", "•". Counted by the parser. */
  marker: string;
  /** A task list: ticked or not. */
  checked?: boolean;
};

export type Block =
  | { type: 'heading'; level: 1 | 2 | 3; spans: Span[] }
  | { type: 'text'; spans: Span[] }
  | { type: 'list'; ordered: boolean; items: ListEntry[] }
  | { type: 'code'; lang?: string; text: string }
  | { type: 'quote'; blocks: Block[] }
  | { type: 'table'; align: ('left' | 'center' | 'right')[]; head: Span[][]; rows: Span[][][] }
  | { type: 'rule' };

// ---------------------------------------------------------------------------- items

/** All times are milliseconds since 1970. */
export type Item =
  | MineItem
  | AnswerItem
  | WorkItem
  | QuestionItem
  | CardItem
  | NoticeItem
  | DayItem;

/**
 * A file in a message or at the field. A picture (`type` begins with "image/") is a
 * thumbnail of a size that is known before it is there, everything else a card.
 */
export type ChatFile = {
  id: string;
  name: string;
  /** Bytes. */
  size?: number;
  /** The media type, "image/jpeg". */
  type?: string;
  /** Where the picture is on the device. Without it `pictures` says so, once `onPictures` asked. */
  uri?: string;
};

export type MineItem = {
  kind: 'mine';
  /** The id that `onSend` gave. The bubble is already there under this id. */
  id: string;
  /** May be empty when there are files. */
  text: string;
  files?: ChatFile[];
  /** Shown above it, when somebody else than the reader wrote it. */
  author?: string;
  /**
   * Another person wrote it: it stands on the left, on `surface`, and not on the right in the
   * colour of one's own words. Android does not know it yet and shows it as one's own.
   */
  theirs?: boolean;
  at?: number;
  /** `waiting`: it is with the server, which is still busy with something else. */
  state: 'sending' | 'waiting' | 'sent' | 'failed';
};

export type AnswerItem = {
  kind: 'answer';
  id: string;
  /**
   * Markdown. While `done` is false this is what had arrived when the item was first
   * given; more comes by `ref.append(id, delta)`. With `done` it is the whole answer.
   */
  text: string;
  done: boolean;
  at?: number;
};

export type WorkStep = {
  id?: string;
  label: string;
  /** Mono, one line: a file, a command. */
  detail?: string;
  state: 'running' | 'done' | 'failed';
};

export type WorkItem = {
  kind: 'work';
  id: string;
  steps: WorkStep[];
  /** When it began: the elapsed time counts on by itself while `seconds` is missing. */
  since: number;
  /** How long it took. Given = it is over, and folds to one line. */
  seconds?: number;
};

export type Answer = {
  choices: string[];
  /** Own words. */
  text?: string;
};

export type Question = {
  header?: string;
  text: string;
  multi?: boolean;
  options: { label: string; about?: string }[];
  /** Whether own words are possible. */
  own?: boolean;
};

export type QuestionItem = {
  kind: 'question';
  id: string;
  questions: Question[];
  /** One for each question. Given = it folds to the choice. */
  answered?: Answer[];
  /** `busy` between the tap and the server's word; `closed`: nobody can answer it any more. */
  state?: 'busy' | 'closed';
};

export type CardPart =
  | { as: 'text'; text: string }
  /** What it says now: struck. */
  | { as: 'before'; label?: string; text: string }
  /** What it would say: highlighted. */
  | { as: 'after'; label?: string; text: string }
  | { as: 'facts'; facts: { label: string; value: string }[] }
  | { as: 'link'; title: string; detail?: string; href: string };

export type Action = { id: string; label: string; main?: boolean };

export type CardItem = {
  kind: 'card';
  id: string;
  tone: 'plain' | 'change';
  title: string;
  /** One quiet line below the title. */
  detail?: string;
  parts: CardPart[];
  actions: Action[];
  state?: 'busy' | 'done' | 'failed';
  /** What became of it, in one sentence. */
  note?: string;
};

export type NoticeItem = {
  kind: 'notice';
  id: string;
  text: string;
  tone?: Tone;
  action?: Action;
};

export type DayItem = { kind: 'day'; id: string; text: string };

// ---------------------------------------------------------------------------- around

export type Presence = {
  /**
   * idle      the light drifts
   * thinking  the terminator goes round, once in 3 s
   * writing   it brightens with each piece of text
   * asking    it stands still and waits, with the waiting rim
   * away      a new moon: ended, or cut off
   * From `writing` or `thinking` to `idle` there is one soft pulse.
   */
  state: 'idle' | 'thinking' | 'writing' | 'asking' | 'away';
  figure: 'moon' | 'orb';
  /** The phase it rests at, 0..1. */
  progress: number;
  /** Beside the figure, while it is not idle: "Thinks". Also between two tools, and gone with the first words. */
  label?: string;
};

export type Composer = {
  placeholder: string;
  /** false: there is no field, only `note`. */
  enabled: boolean;
  /** true while the server can be stopped: with an empty field, send becomes stop. */
  canStop: boolean;
  /** A quiet plus at the left of the field; a tap is `onAttach`. Without it there is nothing. */
  canAttach?: boolean;
  /** With these a tap on the plus opens the platform's menu, and `onAttach` says which one it was. */
  attach?: AttachOption[];
  /**
   * What goes with the next message, small above the text. While one is not `ready`, send
   * waits for it and says `words.filesWait`; one that failed holds it until it is removed
   * or tried again. The host takes them away when `onSend` names them.
   */
  files?: ComposerFile[];
  /** One sentence above the field, or in its place. */
  note?: string;
  /** Most characters that can be sent. */
  max?: number;
  /** What was in the field the last time. Read once; afterwards `ref.setDraft`. */
  draft?: string;
  /**
   * What one may switch for the answers to come. One quiet word in a lower row of the
   * field: the labels of what is chosen, with commas. A tap opens the platform's menu,
   * one group each; while `canStop` it says `words.nextAnswer` there. Without choices
   * the field has no lower row.
   */
  choices?: Choice[];
};

export type AttachOption = { id: string; label: string; icon: 'photos' | 'camera' | 'file' };

export type ComposerFile = ChatFile & {
  state: 'waiting' | 'uploading' | 'ready' | 'failed';
  /** 0 to 1, while it is `uploading`. */
  progress?: number;
  /** Why it failed, in a few words. */
  note?: string;
};

export type Choice = {
  id: string;
  label: string;
  /** The `id` of the option in force; the host changes it after `onChoice`. */
  value?: string;
  options: { id: string; label: string; note?: string }[];
};

export type Starter = { text: string; /** What is sent, when it is more than what is shown. */ send?: string };

export type Insets = {
  /** What lies over the list at the top: a translucent header. */
  top: number;
  /** What lies over the bottom when the keyboard is down: a tab bar, the home indicator. */
  bottom: number;
};

/** Every visible word. `{n}` and `{time}` are filled in. */
export type Words = {
  send: string;
  stop: string;
  attach: string;
  copy: string;
  copied: string;
  share: string;
  quote: string;
  retry: string;
  /** The button that goes to the end. */
  newBelow: string;
  /** Below a bubble. */
  sending: string;
  waiting: string;
  failed: string;
  /** "Worked {time}, {n} steps", and for one step. */
  worked: string;
  workedOne: string;
  seconds: string;
  minutes: string;
  hours: string;
  /** Questions: the field for own words, the button, and what a closed one says. */
  ownWords: string;
  answer: string;
  closed: string;
  /** Said by a screen reader. */
  you: string;
  them: string;
  showSteps: string;
  hideSteps: string;
  /** At the foot of a person's message that is cut, and of one that was. */
  showAll: string;
  showLess: string;
  /** Said by a screen reader of one that is cut. */
  shortened: string;
  /** Above the field, while send waits for files. */
  filesWait: string;
  /** The same, when one of them failed. */
  filesFailed: string;
  /** For a screen reader, with the name of the file. */
  openFile: string;
  removeFile: string;
  /** Leaves the picture that is shown large. */
  close: string;
  retryFile: string;
  uploading: string;
  uploaded: string;
  /** Sizes of files. */
  bytes: string;
  kilobytes: string;
  megabytes: string;
  /** In the menu of the choices, while an answer runs. */
  nextAnswer: string;
  /** For a screen reader, before the old and the new text of a card that has no label of its own. */
  before: string;
  after: string;
};

// ---------------------------------------------------------------------------- theme

/** `#RRGGBB` or `#RRGGBBAA`, nothing else. */
export type Color = string;

export type MoonStage = { at: number; shine: Color; limb: Color; halo: Color };

export type ThemeColors = {
  background: Color;
  /** One step nearer: code, table heads, the ground of a question. */
  surface: Color;
  /** Two steps nearer: cards, the composer where there is no glass. */
  raised: Color;
  /** Over the blur of the composer, where the system has no glass of its own. */
  glass: Color;
  text: Color;
  /** Second line, facts, placeholders. AA on `background` and `raised`. */
  muted: Color;
  /** The few lines there are: a table's, a checkbox. */
  line: Color;
  accent: Color;
  onAccent: Color;
  /** Something is at work right now: the running step's time, a mark. Never a lasting state. */
  live: Color;
  /** The bubble: a gradient, lit from the upper left. `onMine` is read on both ends. */
  mine: readonly [Color, Color];
  onMine: Color;
  waiting: Color;
  broken: Color;
  /** Only in the moment something is done. */
  done: Color;
  /** Ground and text of what a change adds. */
  added: Color;
  onAdded: Color;
  /**
   * The one glow: behind the large figure of an empty chat, and once around the small
   * one at a new step. Never on text.
   */
  aurora: readonly [Color, Color, Color];
  moon: {
    night: Color;
    light: Color;
    relief: Color;
    /**
     * Its colours by `progress`, sorted by `at`: the earth's light on the dark side, the
     * edge of the lit one, the glow. Between two stages they mix; outside the nearest holds.
     */
    stages: readonly MoonStage[];
    /** With `moon.picture` only: how much of `relief` lies over the light, 0 to 1. Without it, nothing. */
    veil?: number;
  };
};

/** What `require` gives for a picture in the bundle, or where one is. */
export type MoonPicture = number | { uri: string };

export type Theme = {
  /** `system` follows the phone. */
  scheme: 'system' | 'light' | 'dark';
  light: ThemeColors;
  dark: ThemeColors;
  /**
   * The surface of the moon, for an app that has a moon of its own (iOS and Android). A
   * square picture of the full moon that touches all four sides: how opaque a point is says
   * how much light comes from there, its colour says nothing. The chat lights it in the
   * colours of the theme, at every phase. README.md, "The figure".
   */
  moon: { picture?: MoonPicture };
  /**
   * PostScript names of fonts the app has in its bundle, one per weight; `undefined`
   * is the system's font in that weight. Never ask for a weight next to a name.
   */
  font: {
    regular?: string;
    medium?: string;
    semibold?: string;
    italic?: string;
    display?: string;
    mono?: string;
  };
  /** Points at 100 %; the system's text size scales them, up to 200 %. */
  size: { display: number; title: number; heading: number; body: number; fact: number; mono: number };
  /** Lines, as a multiple of the size. */
  leading: { tight: number; body: number };
  radius: { bubble: number; card: number; field: number; code: number };
  space: { gutter: number; /** between items */ item: number; /** between blocks */ block: number };
};

/** Every group may be given in part; the rest is the default of `theme.ts`. */
export type ThemeInput = {
  [K in keyof Theme]?: K extends 'light' | 'dark'
    ? Partial<Omit<ThemeColors, 'moon'>> & { moon?: Partial<ThemeColors['moon']> }
    : Theme[K] extends object
      ? Partial<Theme[K]>
      : Theme[K];
};

// ---------------------------------------------------------------------------- the view

/** What a link is shown as; `undefined` leaves it a link. */
export type LinkResolver = (href: string, text: string) => ChipSpan['chip'] | undefined;

export type AgentChatProps = {
  /** Oldest first. Diffed by id; keep the object of an item that did not change. */
  items: Item[];
  presence: Presence;
  theme?: ThemeInput;
  words?: Partial<Words>;
  composer: Composer;
  /** The empty chat: a large figure, a line in display type, and what one could ask. */
  greeting?: string;
  starters?: Starter[];
  /** Whether `onOlder` can bring more. */
  hasOlder?: boolean;
  /**
   * How many lines of a person's own message stay when it is long; the rest comes with
   * `words.showAll`. It is cut only when at least four more would be hidden. Default 10; 0 cuts none.
   */
  promptLines?: number;
  /**
   * Where the pictures of the messages are on the device, by the id of the file. An empty
   * string: it could not be had. `onPictures` asks for those that are missing.
   */
  pictures?: Record<string, string>;
  insets?: Partial<Insets>;
  resolveLink?: LinkResolver;
  style?: StyleProp<ViewStyle>;

  /** The bubble is already shown under this id: put a `mine` item with it into `items`. */
  onSend: (event: { id: string; text: string; files?: string[] }) => void;
  onStop?: () => void;
  /** The host picks the file or picture; the chat only asks for it. `id` is that of `composer.attach`. */
  onAttach?: (event: { id?: string }) => void;
  /** Pictures from the clipboard, already files on the device. Only with `canAttach`. */
  onPaste?: (event: { files: { uri: string; name: string; type: string }[] }) => void;
  /** A tap on a file in a message, `item`, or at the field. `ref.openFile` shows it. */
  onFile?: (event: { file: string; item?: string }) => void;
  onFileRemove?: (event: { file: string }) => void;
  onFileRetry?: (event: { file: string }) => void;
  /** These pictures come into sight and are not on the device yet: `pictures` answers. */
  onPictures?: (event: { files: string[] }) => void;
  /** `question` is the item's id. One answer for each of its questions. */
  onAnswer?: (event: { question: string; answers: Answer[] }) => void;
  /** Of a card or a notice. */
  onAction?: (event: { item: string; action: string }) => void;
  onLink?: (event: { url: string }) => void;
  /** At most every 300 ms, and at once when the view goes. */
  onDraft?: (event: { text: string }) => void;
  onOlder?: () => void;
  onRetry?: (event: { id: string }) => void;
  /** `id` of the choice, `value` the option's id. */
  onChoice?: (event: { id: string; value: string }) => void;
};

export type AgentChatRef = {
  /** With `anew` what had arrived is void: the text begins again with this. */
  append: (id: string, delta: string, anew?: boolean) => void;
  scrollToEnd: (animated?: boolean) => void;
  focus: () => void;
  /**
   * Files that a message took along and that are still in `composer.files` are at the field again as well.
   * `notSent` is the id that `onSend` gave, of a message that did not go after all: without it, and without an
   * item of that id, its bubble would go on being sent.
   * The text takes the place of what is written there, so give both when that is to stay. A message that waited there
   * for its files waits no more: it goes at the next press.
   */
  setDraft: (text: string, notSent?: string) => void;
  /**
   * Shows a file that is on the device, large and with the platform's own way to share it.
   * It grows out of the thumbnail of `file`, where that is on the screen.
   */
  openFile: (open: { uri: string; name: string; file?: string; type?: string }) => void;
};

// ---------------------------------------------------------------------------- the native side

/** What an answer is by the time it gets there: parsed, with clean text for copy and speech. */
export type NativeAnswer = Omit<AnswerItem, 'text'> & { blocks: Block[]; plain: string };
export type NativeItem = Exclude<Item, AnswerItem> | NativeAnswer;

/**
 * [id, the JSON text of a NativeItem]. The same item gives the same string, so a
 * native side compares strings and parses only what changed.
 */
export type NativeRow = [id: string, json: string];

/** The props of the native view `KarmaxChat`. The events carry the same payloads as above. */
export type NativeChatProps = {
  rows: NativeRow[];
  presence: Presence;
  theme: Omit<Theme, 'moon'> & { moon: { picture?: string } };
  words: Words;
  composer: Composer;
  greeting?: string;
  starters: Starter[];
  hasOlder: boolean;
  promptLines: number;
  pictures: Record<string, string>;
  insets: Insets;
};

/** The functions of the native view. */
export type NativeChatRef = {
  /**
   * The blocks from index `from` on are now these (JSON text of Block[]). What is before
   * `from` is final and is never touched again. What is new in the last block fades in by
   * words; a block that changes its kind is replaced in place. At most once per frame.
   * For an id that has no row yet: keep it until the row comes. While an answer is not
   * done the row counts only the first time, afterwards the patches lead; a row with
   * `done` that has the same blocks changes nothing.
   */
  patch: (id: string, from: number, blocks: string, done: boolean) => Promise<void>;
  scrollToEnd: (animated: boolean) => Promise<void>;
  focus: () => Promise<void>;
  /** `notSent` empty: there is none. */
  setDraft: (text: string, notSent: string) => Promise<void>;
  openFile: (uri: string, name: string, file: string, type: string) => Promise<void>;
};
