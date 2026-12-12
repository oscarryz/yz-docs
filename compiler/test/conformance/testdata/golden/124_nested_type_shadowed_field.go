package main

import std "yz/runtime/rt"

type _fooBar struct {
	std.Cown
	_outer *Foo
	name std.String
}

func New_fooBar(_outer *Foo, name std.String) *_fooBar {
	return &_fooBar{
		_outer: _outer,
		name: name,
	}
}

func (self *_fooBar) String() string {
	return "_fooBar(_outer: " + std.StringifyRepr(self._outer) + ", name: " + std.StringifyRepr(self.name) + ")"
}

func (self *_fooBar) rename() std.Unit {
	self.name = std.NewString("z")
	return std.TheUnit
}

func (self *_fooBar) Rename() std.Unit {
	return std.LazyUnit(std.Schedule(&self.Cown, func() std.Unit {
		return self.rename()
	}))
}

func (self *_fooBar) where() std.String {
	return self.name.Plus(std.NewString("@")).Plus(self._outer.city)
}

func (self *_fooBar) Where() std.String {
	return std.LazyString(std.Schedule(&self.Cown, func() std.String {
		return self.where()
	}))
}

type Foo struct {
	std.Cown
	name std.String
	city std.String
}

func NewFoo(name std.String, city std.String) *Foo {
	return &Foo{
		name: name,
		city: city,
	}
}

func (self *Foo) String() string {
	return "Foo(name: " + std.StringifyRepr(self.name) + ", city: " + std.StringifyRepr(self.city) + ")"
}

func (self *Foo) Name() std.String {
	return self.name
}

func (self *Foo) City() std.String {
	return self.city
}

type _mainBoc struct {
	std.Cown
}

func (self *_mainBoc) String() string {
	return "{ " + "call: {}" + " }"
}

func (self *_mainBoc) Call() std.Unit {
	return std.LazyUnit(std.NewThunk(func() std.Unit {
		_bg0 := &std.BocGroup{}
		var f *Foo
		var b *_fooBar
		std.Schedule(&self.Cown, func() std.Unit {
			f = NewFoo(std.NewString("a"), std.NewString("paris"))
			b = New_fooBar(f, std.NewString("x"))
			_st0 := b.Rename()
			_bg0.Add(func() { _st0.Await() })
			return std.TheUnit
		}).Force()
		_bg0.Wait()
		std.Print(b.name)
		std.Print(f.name)
		std.Print(b.Where())
		return std.TheUnit
	}))
}

var Main = &_mainBoc{}

func main() {
	Main.Call().Force()
}
