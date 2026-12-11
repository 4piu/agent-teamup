import {createContext, useContext} from "react";
import type {Member} from "./types";

/**
 * What a member card needs to start a message: present only while a channel is open with its composer. `canMessage` is the
 * composer's own recipient eligibility; `message` makes the member the only recipient and puts focus in the message box.
 */
export type MessageFromCard = {canMessage: (memberID: string) => boolean; message: (member: Member) => void};
export const MessageFromCardContext = createContext<MessageFromCard | null>(null);
export const useMessageFromCard = () => useContext(MessageFromCardContext);
