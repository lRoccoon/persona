export interface EarlyWire {
  status: number;
  type: ResponseType;
  redirected: boolean;
  contentType: string;
  etag: string | null;
  text: string;
}

export interface PersonaEarlyReads {
  v: 1;
  instance: string;
  token: string;
  lang: string;
  manager: string;
  base: string;
  assistant: {
    url: string;
    at: number;
    answer: Promise<EarlyWire | null>;
    abort(): void;
  };
}

declare global {
  interface Window {
    __personaEarlyReads?: PersonaEarlyReads;
  }
}
