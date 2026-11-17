import {describe, expect, it} from "vitest";
import {boundsMessage, changeUnit, configNumber, formatSettingValue, openingNumber, unitChoices} from "./config-units";
import {channelMenuItems} from "./channel-row";
import type {MenuOrder} from "./member-menu";

describe("U-2 PAGETIDY human units", () => {
  it.each([
    [600000,"duration_ms","10",60000], [1500,"duration_ms","1500",1], [0,"duration_ms","0",1],
    [86400000,"duration_ms","1",86400000], [25165824,"bytes","24",1048576], [1023,"bytes","1023",1], [1,"bytes","1",1]
  ] as const)("opens %s %s exactly", (value,unit,number,factor) => expect(openingNumber(value,unit)).toEqual({number,factor}));
  it("converts whole values and reinterprets non-whole conversions", () => {
    expect(changeUnit({number:"1500",factor:1},1000)).toEqual({number:"1500",factor:1000});
    expect(changeUnit({number:"120",factor:1000},60000)).toEqual({number:"2",factor:60000});
    expect(configNumber({number:"15",factor:60000},false,null)).toBe(900000);
    expect(configNumber({number:"15",factor:60000},true,-1)).toBe(-1);
    expect(configNumber({number:"15",factor:60000},false,-1)).toBe(900000);
    expect(configNumber({number:"1.5",factor:1000},false,null)).toBeUndefined();
    expect(configNumber({number:"9007199254740992",factor:1},false,null)).toBeUndefined();
  });
  it("formats singulars, defaults and bounds in their smallest whole form", () => {
    expect(boundsMessage({unit:"duration_ms",minimum:10000,maximum:86400000})).toBe("Use 10 seconds to 1 day.");
    expect(boundsMessage({unit:"percent",minimum:1,maximum:100})).toBe("Use 1 to 100.");
    expect(boundsMessage({unit:"count",minimum:1,maximum:null})).toBe("Use at least 1.");
    expect(boundsMessage({unit:"bytes",minimum:1024,maximum:1048576})).toBe("Use 1 KB to 1 MB.");
    expect(formatSettingValue(1,"bytes")).toBe("1 byte");
    expect(formatSettingValue(-1,"duration_ms",-1)).toBe("Never");
    expect(formatSettingValue(80,"percent")).toBe("80%");
    expect(formatSettingValue(100,"per_second")).toBe("100 per second");
    expect(unitChoices("duration_ms").map(v=>v.label)).toEqual(["milliseconds","seconds","minutes","hours","days"]);
  });
});
describe("U-3 PAGETIDY channel menu", () => {
  const order:MenuOrder={up:()=>{},down:()=>{},upUnavailable:"It is already first."};
  it.each([true,false])("keeps ordered icons and unavailable moves for administrator=%s", administrator => {
    expect(channelMenuItems(administrator,true,true,order)).toEqual([
      {id:"edit",label:administrator?"Edit channel":"Channel details",icon:administrator?"edit":"info"},
      {id:"read",label:"Mark all as read",icon:"check",disabled:true},
      {id:"up",label:"Move up",icon:"up",unavailable:true},
      {id:"down",label:"Move down",icon:"down",unavailable:false}
    ]);
    const bottom={...order,upUnavailable:undefined,downUnavailable:"It is already last."};
    expect(channelMenuItems(administrator,false,false,bottom).map(v=>v.id)).toEqual(["edit","up","down"]);
    expect(channelMenuItems(administrator,false,false,bottom).at(-1)?.unavailable).toBe(true);
  });
});
